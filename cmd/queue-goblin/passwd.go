package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/UnixDaemon12/queue-goblin/internal/auth"
	"github.com/UnixDaemon12/queue-goblin/internal/datafmt"
)

// runPasswd sets the admin password. On a terminal it asks twice with echo
// off; otherwise it reads one line from standard input, so it can be piped
// from a secrets file. The password never appears in argv or the
// environment.
func runPasswd(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: queue-goblin passwd   (reads the new password from the terminal or standard input)")
		return 2
	}
	dir, dirNotice, err := dataDirFor(getenv)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if dirNotice != "" {
		fmt.Fprintln(stderr, "queue-goblin: notice:", dirNotice)
	}
	// Data a newer release wrote is never changed by this one.
	if err := datafmt.Refuse(dir); err != nil {
		printError(stderr, err)
		return 1
	}
	var pw string
	if f, ok := stdin.(*os.File); ok && isTerminal(f) {
		pw, err = askTwice(f, stderr)
	} else {
		pw, err = readLine(stdin)
	}
	if err != nil {
		printError(stderr, err)
		return 1
	}
	h, err := auth.NewHash(pw)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if err := auth.SaveHash(dir, h); err != nil {
		printError(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "Admin password saved. Browsers that were signed in must sign in again.")
	return 0
}

func readLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, auth.MaxPasswordLen+2)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("cannot read the password")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// askTwice turns terminal echo off, asks for the password twice, and always
// turns echo back on.
func askTwice(tty *os.File, out io.Writer) (string, error) {
	restore, err := echoOff(tty)
	if err != nil {
		return "", errors.New("cannot turn off terminal echo; pipe the password in instead, for example: printf '%s\\n' \"$PW\" | queue-goblin passwd")
	}
	// Ctrl-C (or a SIGTERM) would end the process before the deferred
	// call runs and leave the terminal without echo: catch it, turn echo
	// back on, then exit.
	stop := restoreOnSignal(func() { _ = restore(); fmt.Fprintln(out) }, os.Exit)
	defer func() {
		stop()
		_ = restore()
	}()
	r := bufio.NewReader(tty)
	ask := func(prompt string) (string, error) {
		fmt.Fprint(out, prompt)
		line, err := r.ReadString('\n')
		fmt.Fprintln(out)
		if err != nil {
			return "", errors.New("cannot read the password")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	a, err := ask("New admin password (at least 12 characters): ")
	if err != nil {
		return "", err
	}
	b, err := ask("Same password again: ")
	if err != nil {
		return "", err
	}
	if a != b {
		return "", errors.New("the two passwords do not match")
	}
	return a, nil
}

// restoreOnSignal runs restore and then exit(130 for an interrupt, 143 for
// SIGTERM) if one of those signals arrives before stop is called.
func restoreOnSignal(restore func(), exit func(int)) (stop func()) {
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case sig := <-sigc:
			restore()
			code := 130
			if sig == syscall.SIGTERM {
				code = 143
			}
			exit(code)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sigc)
		close(done)
		<-finished
	}
}
