package arr

import (
	"context"
	"errors"
	"sync"
)

// Settings are the app settings the setup check compares with the guides.
// They come from three settings calls that hold no keys or passwords:
// media management, naming and download-client handling.
type Settings struct {
	// Settings > Media Management.
	Hardlinks           bool   `json:"hardlinks"`           // Use Hardlinks instead of Copy
	PropersAndRepacks   string `json:"propersAndRepacks"`   // preferAndUpgrade, doNotUpgrade, doNotPrefer
	AnalyseVideo        bool   `json:"analyseVideo"`        // Analyse video files
	ImportExtraFiles    bool   `json:"importExtraFiles"`    // Import Extra Files
	ExtraFileExtensions string `json:"extraFileExtensions"` // e.g. "srt"
	SkipFreeSpaceCheck  bool   `json:"skipFreeSpaceCheck"`
	MinFreeSpaceMB      int    `json:"minFreeSpaceMB"`
	RecycleBin          bool   `json:"recycleBin"` // a recycle bin folder is set
	EpisodeTitleNeeded  string `json:"episodeTitleRequired,omitempty"`
	// Settings > Media Management > Episode/Movie Naming.
	Rename             bool   `json:"rename"`
	ReplaceIllegal     bool   `json:"replaceIllegal"`
	StandardFormat     string `json:"standardFormat"` // episode or movie file format
	DailyFormat        string `json:"dailyFormat,omitempty"`
	AnimeFormat        string `json:"animeFormat,omitempty"`
	FolderFormat       string `json:"folderFormat"` // series or movie folder format
	SeasonFolderFormat string `json:"seasonFolderFormat,omitempty"`
	// Settings > Download Clients > Completed / Failed Download Handling.
	CompletedHandling bool `json:"completedHandling"`
	RedownloadFailed  bool `json:"redownloadFailed"`
}

// ReadSettings reads the media management, naming and download-handling
// settings. Sonarr and Radarr only.
func (c *Client) ReadSettings(ctx context.Context) (Settings, error) {
	if c.flavor == Prowlarr {
		return Settings{}, ErrUnsupported
	}
	var mm struct {
		CopyUsingHardlinks              bool   `json:"copyUsingHardlinks"`
		DownloadPropersAndRepacks       string `json:"downloadPropersAndRepacks"`
		EnableMediaInfo                 bool   `json:"enableMediaInfo"`
		ImportExtraFiles                bool   `json:"importExtraFiles"`
		ExtraFileExtensions             string `json:"extraFileExtensions"`
		SkipFreeSpaceCheckWhenImporting bool   `json:"skipFreeSpaceCheckWhenImporting"`
		MinimumFreeSpaceWhenImporting   int    `json:"minimumFreeSpaceWhenImporting"`
		RecycleBin                      string `json:"recycleBin"`
		EpisodeTitleRequired            string `json:"episodeTitleRequired"`
	}
	var nm struct {
		RenameEpisodes           *bool  `json:"renameEpisodes"`
		RenameMovies             *bool  `json:"renameMovies"`
		ReplaceIllegalCharacters bool   `json:"replaceIllegalCharacters"`
		StandardEpisodeFormat    string `json:"standardEpisodeFormat"`
		DailyEpisodeFormat       string `json:"dailyEpisodeFormat"`
		AnimeEpisodeFormat       string `json:"animeEpisodeFormat"`
		SeriesFolderFormat       string `json:"seriesFolderFormat"`
		SeasonFolderFormat       string `json:"seasonFolderFormat"`
		StandardMovieFormat      string `json:"standardMovieFormat"`
		MovieFolderFormat        string `json:"movieFolderFormat"`
	}
	var dc struct {
		EnableCompletedDownloadHandling bool `json:"enableCompletedDownloadHandling"`
		AutoRedownloadFailed            bool `json:"autoRedownloadFailed"`
	}
	var errs [3]error
	var wg sync.WaitGroup
	outs := [...]any{&mm, &nm, &dc}
	// The paths sit in the read call's own range, so the pinned read list
	// renders each one.
	for i, p := range []string{"/config/mediamanagement", "/config/naming", "/config/downloadclient"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = c.getOnce(ctx, c.api(p), nil, outs[i])
		}()
	}
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return Settings{}, err
	}
	s := Settings{Hardlinks: mm.CopyUsingHardlinks, PropersAndRepacks: mm.DownloadPropersAndRepacks, AnalyseVideo: mm.EnableMediaInfo,
		ImportExtraFiles: mm.ImportExtraFiles, ExtraFileExtensions: clipName(mm.ExtraFileExtensions),
		SkipFreeSpaceCheck: mm.SkipFreeSpaceCheckWhenImporting, MinFreeSpaceMB: mm.MinimumFreeSpaceWhenImporting,
		RecycleBin: mm.RecycleBin != "", EpisodeTitleNeeded: mm.EpisodeTitleRequired,
		ReplaceIllegal: nm.ReplaceIllegalCharacters, CompletedHandling: dc.EnableCompletedDownloadHandling, RedownloadFailed: dc.AutoRedownloadFailed}
	if c.flavor == Radarr {
		s.Rename = nm.RenameMovies != nil && *nm.RenameMovies
		s.StandardFormat, s.FolderFormat = clipFormat(nm.StandardMovieFormat), clipFormat(nm.MovieFolderFormat)
	} else {
		s.Rename = nm.RenameEpisodes != nil && *nm.RenameEpisodes
		s.StandardFormat, s.DailyFormat, s.AnimeFormat = clipFormat(nm.StandardEpisodeFormat), clipFormat(nm.DailyEpisodeFormat), clipFormat(nm.AnimeEpisodeFormat)
		s.FolderFormat, s.SeasonFolderFormat = clipFormat(nm.SeriesFolderFormat), clipFormat(nm.SeasonFolderFormat)
	}
	return s, nil
}

// clipFormat bounds a naming format (they are a few hundred characters).
func clipFormat(s string) string {
	if r := []rune(s); len(r) > 1000 {
		return string(r[:1000])
	}
	return s
}
