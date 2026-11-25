package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/suite/provider"
)

// queue-goblin pairs: the provider's CLI (pairing spec 7), over the admin
// socket of the Queue Goblin running on this machine (pair_socket.go). It runs
// as Queue Goblin's own user: sudo -u queue-goblin queue-goblin pairs ..., or in a
// container docker exec -it <container> /queue-goblin pairs ....
//
// It prints the pairing code to the terminal only (never through a
// logger, never to a file), and refuses when standard output is not a
// terminal unless -print-code is given. It reads the other tool's three
// words from the terminal, never from an argument. It strips control,
// escape and bidirectional characters from everything the other tool
// named itself before printing it (contract case 16).

const pairsUsage = `usage: queue-goblin pairs <command> [flags]

commands (run as Queue Goblin's own user, on the machine Queue Goblin runs on):
  open -address URL [-only-from IP|CIDR] [-print-code]
                         open a pairing window; prints its code once
  close                  close the window; its code stops working
  list                   the window, waiting requests and pairings
  show <short-id>        a waiting request, with the three words Queue Goblin shows
  approve <short-id> [-bundles a,b] [-replace|-second-instance] [-only-from IP|CIDR]
                         allow it, granting every offered bundle it asks
                         for (-bundles narrows); asks for its three words
  deny <short-id>        deny a waiting request
  grant -bundles a,b [-asked c,d] <pair>
                         give a pairing these bundles; -asked is the list it
                         asked for, as list prints it, and the grant is
                         refused if that list changed since; nothing is
                         granted without this
  reverse -address URL <pair>
                         the address of the data a paired tool offers back
  revoke <pair>          end a pairing (the pair ID from list)
  resume <pair>          resume a dormant pairing
  disconnect-all         end every pairing and replace Queue Goblin's pairing key
`

// pairsIO is where the CLI reads and writes, and whether each end is a
// terminal.
type pairsIO struct {
	in            io.Reader
	out, err      io.Writer
	inTTY, outTTY bool
	container     bool // running in a container (its output may reach the log driver)
}

func runPairs(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	pio := pairsIO{in: os.Stdin, out: stdout, err: stderr, inTTY: isTerminal(os.Stdin), container: inContainer()}
	if f, ok := stdout.(*os.File); ok {
		pio.outTTY = isTerminal(f)
	}
	return pairsCmd(args, getenv, pio)
}

// inContainer reports a Docker or Podman container.
func inContainer() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func pairsCmd(args []string, getenv func(string) string, pio pairsIO) int {
	if len(args) == 0 {
		fmt.Fprint(pio.err, pairsUsage)
		return 2
	}
	fs := flag.NewFlagSet("queue-goblin pairs "+args[0], flag.ContinueOnError)
	fs.SetOutput(pio.err)
	address := fs.String("address", "", "the address the other tool will use, https://host[:port]")
	onlyFrom := fs.String("only-from", "", "accept only from this IP address or CIDR range")
	printCode := fs.Bool("print-code", false, "print the code even when standard output is not a terminal")
	bundles := fs.String("bundles", "", "grant only these bundles, comma-separated (default: every requested bundle this version offers)")
	asked := fs.String("asked", "", "the bundles the pairing asked for, comma-separated, exactly as list printed them")
	replace := fs.Bool("replace", false, "replace the existing pairing with this name or key")
	second := fs.Bool("second-instance", false, "add as a second instance")
	rest, ok := parseInterleaved(fs, args[1:])
	if !ok {
		return 2
	}
	narrowed := false // -bundles was given: grant only those
	usage := func() int { fmt.Fprint(pio.err, pairsUsage); return 2 }
	req := sockRequest{Cmd: args[0]}
	switch args[0] {
	case "open":
		if len(rest) != 0 {
			return usage()
		}
		if !pio.outTTY && !*printCode {
			fmt.Fprintln(pio.err, "queue-goblin: standard output is not a terminal, so the code could end up in a log or a file. Run this in a terminal (docker exec -it), or add -print-code.")
			return 1
		}
		req.Address = *address
		if *onlyFrom != "" {
			req.OnlyFrom = []string{*onlyFrom}
		}
	case "close", "list", "disconnect-all":
		if len(rest) != 0 {
			return usage()
		}
	case "show", "deny":
		if len(rest) != 1 {
			return usage()
		}
		req.ID = strings.ToUpper(strings.ReplaceAll(rest[0], " ", ""))
	case "revoke", "resume":
		if len(rest) != 1 {
			return usage()
		}
		req.Pair = strings.ToUpper(strings.ReplaceAll(rest[0], " ", ""))
	case "grant":
		if len(rest) != 1 || *bundles == "" {
			return usage()
		}
		req.Pair = strings.ToUpper(strings.ReplaceAll(rest[0], " ", ""))
		req.Bundles = strings.Split(*bundles, ",")
		if *asked != "" {
			req.Shown = strings.Split(*asked, ",") // the list the admin was shown (6.4, 12.4.5)
		}
	case "reverse":
		if len(rest) != 1 || *address == "" {
			return usage()
		}
		req.Pair = strings.ToUpper(strings.ReplaceAll(rest[0], " ", ""))
		req.Address = *address
	case "approve":
		if len(rest) != 1 || (*replace && *second) {
			return usage()
		}
		req.ID = strings.ToUpper(strings.ReplaceAll(rest[0], " ", ""))
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "bundles" {
				narrowed = true
			}
		})
		if *bundles != "" {
			req.Bundles = strings.Split(*bundles, ",")
		}
		switch {
		case *replace:
			req.Choice = "replace"
		case *second:
			req.Choice = "second"
		}
		if *onlyFrom != "" {
			req.OnlyFrom = []string{*onlyFrom}
		}
	case "help", "-h", "-help", "--help":
		fmt.Fprint(pio.out, pairsUsage)
		return 0
	default:
		return usage()
	}
	path := filepath.Join(socketDir(getenv), socketName)
	switch req.Cmd {
	case "approve":
		// Show the request first, so the admin compares the words on both
		// screens, then read the other tool's three from the terminal.
		shown, err := askSocket(path, sockRequest{Cmd: "show", ID: req.ID})
		if err != nil {
			printError(pio.err, err)
			return 1
		}
		printPending(pio.out, shown.Pending[0])
		// Allow approves only the list printed here (6.4, 12.4.5).
		req.Shown = []string{}
		for _, b := range shown.Pending[0].Bundles {
			req.Shown = append(req.Shown, b.Name)
		}
		if !narrowed {
			// As the Allow screen ticks them: every requested bundle this
			// version offers; -bundles narrows that set.
			for _, b := range shown.Pending[0].Bundles {
				if b.Offered {
					req.Bundles = append(req.Bundles, b.Name)
				}
			}
		}
		if !pio.inTTY {
			fmt.Fprintln(pio.err, "queue-goblin: the words are read from the terminal only; run this in a terminal (docker exec -it).")
			return 1
		}
		fmt.Fprintf(pio.out, "Type the three words %s shows: ", clean(shown.Pending[0].Name))
		line, err := bufio.NewReader(io.LimitReader(pio.in, 512)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintln(pio.err, "queue-goblin: cannot read the words")
			return 1
		}
		req.Words = strings.TrimSpace(line)
	case "disconnect-all":
		if !pio.inTTY {
			fmt.Fprintln(pio.err, "queue-goblin: Disconnect all asks on the terminal; run this in a terminal (docker exec -it).")
			return 1
		}
		fmt.Fprint(pio.out, "This ends every pairing and replaces Queue Goblin's pairing key. Type disconnect to go on: ")
		line, _ := bufio.NewReader(io.LimitReader(pio.in, 64)).ReadString('\n')
		if strings.TrimSpace(line) != "disconnect" {
			fmt.Fprintln(pio.err, "queue-goblin: nothing changed.")
			return 1
		}
	}
	rep, err := askSocket(path, req)
	if err != nil {
		printError(pio.err, err)
		return 1
	}
	switch req.Cmd {
	case "open":
		printOpened(pio, rep.Opened)
	case "list":
		printList(pio.out, rep)
	case "show":
		printPending(pio.out, rep.Pending[0])
	default:
		fmt.Fprintln(pio.out, clean(rep.Message)) // approve's names the other tool
	}
	return 0
}

// parseInterleaved parses flags before and after the ID, as the usage
// lines show them (flag.Parse alone stops at the first argument that is
// not a flag). Everything after "--" is an argument. It returns the
// arguments that are not flags, in order.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, bool) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, false
		}
		left := fs.Args()
		if len(left) == 0 {
			return rest, true
		}
		if n := len(args) - len(left); n > 0 && args[n-1] == "--" {
			return append(rest, left...), true
		}
		rest, args = append(rest, left[0]), left[1:]
	}
}

// askSocket sends one request and reads its reply.
func askSocket(path string, req sockRequest) (sockReply, error) {
	c, err := net.DialTimeout("unix", path, 3*time.Second)
	if err != nil {
		return sockReply{}, errors.New("no admin socket answers: is Queue Goblin running on this machine, and is this Queue Goblin's own user? (The socket needs Linux; elsewhere pair in the web UI over HTTPS.)")
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(sockDeadline))
	b, err := json.Marshal(req)
	if err != nil {
		return sockReply{}, errors.New("the request could not be written")
	}
	if _, err := c.Write(append(b, '\n')); err != nil {
		return sockReply{}, errors.New("the admin socket closed the connection: only Queue Goblin's own user may pair")
	}
	line, err := bufio.NewReader(io.LimitReader(c, sockMaxReply+1)).ReadBytes('\n')
	if err != nil || len(line) > sockMaxReply {
		return sockReply{}, errors.New("no reply from the admin socket: only Queue Goblin's own user may pair, or it is busy; try again")
	}
	var rep sockReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return sockReply{}, errors.New("the admin socket's reply is not one this CLI reads: are the CLI and the server the same version?")
	}
	if !rep.OK {
		return rep, errors.New(clean(rep.Error))
	}
	switch {
	case req.Cmd == "open" && (rep.Opened == nil || rep.Opened.Code == nil),
		req.Cmd == "show" && len(rep.Pending) != 1:
		return rep, errors.New("the admin socket's reply is not one this CLI reads")
	}
	return rep, nil
}

func printOpened(pio pairsIO, o *openedReply) {
	if pio.container {
		fmt.Fprintln(pio.err, "Note: in a container, run this with docker exec -it only; docker run and docker compose run send their output to the container's log.")
	}
	code := *o.Code
	var groups []string
	for len(code) > 4 {
		groups, code = append(groups, code[:4]), code[4:]
	}
	groups = append(groups, code)
	fmt.Fprintf(pio.out, "Pairing code: %s\n", strings.Join(groups, " "))
	fmt.Fprintf(pio.out, "For %s, valid until %s. Shown once: paste it into the other tool now.\n", o.Authority, o.Expires.Local().Format("15:04"))
}

func printList(w io.Writer, r sockReply) {
	if r.Window != nil {
		fmt.Fprintf(w, "Window open for %s until %s, code used %d of 4 times\n", r.Window.Authority, r.Window.Expires.Local().Format("15:04"), r.Window.ProvenStarts)
	} else {
		fmt.Fprintln(w, "No window open")
	}
	for _, p := range r.Pending {
		reason := ""
		if p.Reason != "" {
			reason = " (" + clean(p.Reason) + ")"
		}
		fmt.Fprintf(w, "Request %s  %s  from %s  %s%s\n", p.ShortID, clean(p.Name), clean(p.Source), p.Outcome, reason)
	}
	if len(r.Pairs) == 0 {
		fmt.Fprintln(w, "Nothing paired")
	}
	for _, p := range r.Pairs {
		fmt.Fprintf(w, "Pair %s  %s  %s  since %s  seen %s\n", p.PairID, clean(p.Name), p.State, p.Allowed.Local().Format("2 Jan 15:04"), p.LastSeen.Local().Format("2 Jan 15:04"))
		if len(p.Grants) > 0 {
			fmt.Fprintf(w, "  Granted %s\n", clean(strings.Join(p.Grants, ", ")))
		}
		// The suggested grant names only bundles this version offers, so
		// it works as printed, and the whole list asked for (-asked), so it
		// is refused if that list changed since (12.4.5); the others are
		// marked as show marks them.
		var offered []string
		for _, b := range p.Requested {
			if !slices.Contains(p.NotOffered, b) {
				offered = append(offered, b)
			}
		}
		if len(offered) > 0 {
			fmt.Fprintf(w, "  Asks for %s: queue-goblin pairs grant -bundles %s -asked %s %s\n", clean(strings.Join(offered, ", ")), clean(strings.Join(offered, ",")),
				clean(strings.Join(p.Requested, ",")), p.PairID)
		}
		for _, b := range p.NotOffered {
			fmt.Fprintf(w, "  Asks for %s (not offered by this version)\n", clean(b))
		}
		if v := p.Reverse; v != nil {
			at := "no address set"
			if v.Address != "" {
				at = "address " + clean(v.Address)
			}
			fmt.Fprintf(w, "  Offers back %s (reverse pair %s), %s\n", clean(strings.Join(v.Bundles, ", ")), v.PairID, at)
		}
	}
}

// printPending is the Allow screen's content (pairs show, section 7):
// the name, source, the address it dialled, the key, the proven-start
// count and the request's state (waiting, or why it ended: the tripwire
// says "code used twice"), the bundles; never the words this tool checks,
// only its own three.
func printPending(w io.Writer, p provider.PendingView) {
	fmt.Fprintf(w, "Calls itself %s, %s %s\n", clean(p.Name), clean(p.Software), clean(p.Version))
	fmt.Fprintf(w, "From %s\n", clean(p.Source))
	fmt.Fprintf(w, "For %s\n", clean(p.Authority))
	fmt.Fprintf(w, "Key %s (%s)\n", p.Fingerprint, p.ShortID)
	fmt.Fprintf(w, "Code used %d of 4 times\n", p.ProvenStarts)
	switch p.Outcome {
	case "pending":
		fmt.Fprintf(w, "Waiting until %s\n", p.Expires.Local().Format("15:04"))
	default:
		state := strings.ToUpper(p.Outcome[:min(1, len(p.Outcome))]) + p.Outcome[min(1, len(p.Outcome)):]
		if p.Reason != "" {
			state += ": " + strings.ReplaceAll(p.Reason, "-", " ")
		}
		fmt.Fprintln(w, clean(state))
	}
	for _, b := range p.Bundles {
		if b.Offered {
			fmt.Fprintf(w, "Asks for %s\n", clean(b.Name))
		} else {
			fmt.Fprintf(w, "Asks for %s (not offered by this version)\n", clean(b.Name))
		}
	}
	for _, c := range p.Conflicts {
		fmt.Fprintf(w, "Already paired as %s (pair %s): approve with -replace or -second-instance\n", clean(c.Name), c.PairID)
	}
	if !p.RevokedBefore.IsZero() {
		fmt.Fprintf(w, "This key was revoked here on %s. If it was stolen, use Disconnect all on that tool first.\n", p.RevokedBefore.Local().Format("2 Jan 2006"))
	}
	fmt.Fprintf(w, "Queue Goblin shows: %s %s %s\n", p.Words[0], p.Words[1], p.Words[2])
}

// clean is a remote string as the CLI prints it (contract case 16): only
// printable characters and plain spaces, so no control, escape or
// bidirectional character reaches the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || (unicode.IsPrint(r) && !unicode.Is(unicode.Cf, r)) {
			return r
		}
		return -1
	}, s)
}
