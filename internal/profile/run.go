package profile

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Backend is the part of an application client the dry run uses.
type Backend interface {
	Flavor() arr.Flavor
	Parse(ctx context.Context, release string) (arr.Parsed, error)
	QualityProfiles(ctx context.Context) ([]arr.QualityProfile, error)
	CustomFormats(ctx context.Context) ([]arr.Format, error)
	File(ctx context.Context, id int) (arr.MediaFile, error)
	Queue(ctx context.Context) ([]arr.QueueEntry, error)
	ReleaseProfiles(ctx context.Context) ([]arr.ReleaseProfile, error)
	DelayProfiles(ctx context.Context) ([]arr.DelayProfile, error)
	SizeLimits(ctx context.Context) (map[int]arr.SizeLimit, error)
	Blocklisted(ctx context.Context, itemID int, release string) (bool, string, error)
}

// Request is one dry run. Release may be empty (profile check only). App
// limits the run to "sonarr" or "radarr". Profile names a profile to judge
// against instead of the item's own.
type Request struct {
	Release string
	App     string
	Profile string
	// Size (bytes) and Protocol ("usenet" or "torrent") are optional; with
	// them the size limits and the delay profile are checked exactly.
	Size     int64
	Protocol string
}

// ProfileName is one profile, for pickers.
type ProfileName struct {
	Service string `json:"service"`
	Name    string `json:"name"`
}

// Outcome is the result for every configured application.
type Outcome struct {
	Verdicts []Verdict     `json:"verdicts,omitempty"`
	Findings []Finding     `json:"findings"`
	Profiles []ProfileName `json:"profiles"`
	Errors   []string      `json:"errors,omitempty"`
}

// maxFiles bounds the existing-file reads for one release (a season pack
// lists every episode).
const maxFiles = 40

type result struct {
	verdict  *Verdict
	findings []Finding
	profiles []ProfileName
	errs     []string
}

// episodeRE is an episode's SxxEyy, a whole word at its start: a name
// with one is Sonarr's (roadmap 2.11).
var episodeRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s\d{1,4}e\d{1,4}(?:[^0-9]|$)`)

// Run checks every backend's profiles and, when a release is given, asks
// each relevant backend for its verdict. With no app chosen, a name with
// an SxxEyy is asked of Sonarr only, when one is set up. When one application recognises the
// release, the others' "matches nothing" answers are dropped.
func Run(ctx context.Context, backends []Backend, req Request) Outcome {
	req.Release = strings.TrimSpace(req.Release)
	req.App = strings.ToLower(strings.TrimSpace(req.App))
	var out Outcome
	if req.Release != "" {
		if err := arr.CheckRelease(req.Release); err != nil {
			out.Errors = append(out.Errors, redact.Error(err))
			req.Release = ""
		}
	}
	if req.App != "" && req.App != "sonarr" && req.App != "radarr" {
		out.Errors = append(out.Errors, "the application must be sonarr or radarr")
		return out
	}
	ask := req.App
	if ask == "" && episodeRE.MatchString(req.Release) && slices.ContainsFunc(backends, func(b Backend) bool { return b.Flavor() == arr.Sonarr }) {
		ask = string(arr.Sonarr) // with no Sonarr set up, every app is asked
	}
	results := make([]result, len(backends))
	var wg sync.WaitGroup
	for i, b := range backends {
		if b.Flavor() != arr.Sonarr && b.Flavor() != arr.Radarr {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = runOne(ctx, b, req, ask)
		}()
	}
	wg.Wait()
	matched := false
	for _, r := range results {
		if r.verdict != nil && r.verdict.Item != "" {
			matched = true
		}
	}
	for _, r := range results {
		out.Findings = append(out.Findings, r.findings...)
		out.Profiles = append(out.Profiles, r.profiles...)
		out.Errors = append(out.Errors, r.errs...)
		if r.verdict != nil && (!matched || r.verdict.Item != "" || req.App != "") {
			out.Verdicts = append(out.Verdicts, *r.verdict)
		}
	}
	if out.Findings == nil {
		out.Findings = []Finding{}
	}
	return out
}

// runOne checks b's profiles and, when the release is asked of it (ask is
// "" for every app, or its name), its verdict.
func runOne(ctx context.Context, b Backend, req Request, ask string) result {
	name := string(b.Flavor())
	var (
		r        result
		profiles []arr.QualityProfile
		formats  []arr.Format
		parsed   arr.Parsed
		perr     error
		ferr     error
		wg       sync.WaitGroup
	)
	wantRelease := req.Release != "" && (ask == "" || ask == name)
	wg.Add(2)
	go func() { defer wg.Done(); profiles, perr = b.QualityProfiles(ctx) }()
	go func() { defer wg.Done(); formats, ferr = b.CustomFormats(ctx) }()
	var (
		parseErr error
		queue    []arr.QueueEntry
		queueErr error
		rules    = Rules{Size: req.Size, Protocol: req.Protocol}
	)
	if wantRelease {
		wg.Add(5)
		go func() { defer wg.Done(); parsed, parseErr = b.Parse(ctx, req.Release) }()
		go func() { defer wg.Done(); queue, queueErr = b.Queue(ctx) }()
		go func() { defer wg.Done(); rules.Releases, rules.ReleaseErr = b.ReleaseProfiles(ctx) }()
		go func() { defer wg.Done(); rules.Delays, rules.DelayErr = b.DelayProfiles(ctx) }()
		go func() { defer wg.Done(); rules.SizeLimits, rules.SizeErr = b.SizeLimits(ctx) }()
	}
	wg.Wait()
	if wantRelease && parseErr == nil && parsed.Matched && parsed.ItemID > 0 {
		rules.BlockRead = true
		rules.Blocklisted, rules.BlockDate, rules.BlockErr = b.Blocklisted(ctx, parsed.ItemID, req.Release)
	}
	if parseErr != nil {
		r.errs = append(r.errs, fmt.Sprintf("%s: could not parse the release: %s", name, redact.Error(parseErr)))
		wantRelease = false
	}
	if perr != nil {
		r.errs = append(r.errs, fmt.Sprintf("%s: could not read the quality profiles: %s", name, redact.Error(perr)))
		return r
	}
	for _, p := range profiles {
		r.profiles = append(r.profiles, ProfileName{Service: name, Name: p.Name})
	}
	if ferr != nil {
		r.errs = append(r.errs, fmt.Sprintf("%s: could not read the custom formats, so unused formats are not checked: %s", name, redact.Error(ferr)))
		formats = nil
	}
	r.findings = Audit(name, profiles, formats)
	if !wantRelease {
		return r
	}
	in := Input{Service: name, Parsed: parsed, Files: map[int]arr.MediaFile{}, FileGroups: map[int]string{}, Queue: queue, Rules: rules}
	if queueErr != nil {
		in.Queue = nil
		r.errs = append(r.errs, fmt.Sprintf("%s: could not read the download queue, so it was not checked: %s", name, redact.Error(queueErr)))
	} else if in.Queue == nil {
		in.Queue = []arr.QueueEntry{}
	}
	if req.Profile != "" {
		p, ok := arr.FindProfile(profiles, 0, req.Profile)
		if !ok {
			if req.App == name {
				r.errs = append(r.errs, fmt.Sprintf("%s has no profile named %q", name, req.Profile))
			}
			if req.App == "" && parsed.Matched {
				r.errs = append(r.errs, fmt.Sprintf("%s has no profile named %q; judged against the item's own profile", name, req.Profile))
			}
		} else {
			in.Profile, in.WhatIf = &p, true
		}
	}
	if in.Profile == nil && parsed.Matched {
		if p, ok := arr.FindProfile(profiles, parsed.ProfileID, ""); ok {
			in.Profile = &p
		}
	}
	if parsed.Matched && in.Profile != nil {
		readFiles(ctx, b, parsed, in.Files, in.FileGroups, &r)
	}
	v := EvaluateContext(ctx, in)
	r.verdict = &v
	return r
}

func readFiles(ctx context.Context, b Backend, p arr.Parsed, files map[int]arr.MediaFile, groups map[int]string, r *result) {
	// A multi-episode file is listed once per episode; read it once.
	var ids []int
	seen := map[int]bool{}
	want := func(id int) {
		if id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	want(p.MovieFileID)
	for _, e := range p.Episodes {
		if e.HasFile {
			want(e.FileID)
		}
	}
	if len(ids) > maxFiles {
		r.errs = append(r.errs, fmt.Sprintf("%s: the release covers %d existing files; only the first %d were read", b.Flavor(), len(ids), maxFiles))
		ids = ids[:maxFiles]
	}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 4)
		bad error
	)
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			f, err := b.File(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if bad == nil {
					bad = err
				}
				return
			}
			files[id] = f
			groups[id] = f.ReleaseGroup // read: "" means the file has no group
		}()
	}
	wg.Wait()
	if bad != nil && !errors.Is(bad, context.Canceled) {
		r.errs = append(r.errs, fmt.Sprintf("%s: could not read an existing file: %s", b.Flavor(), redact.Error(bad)))
	}
}
