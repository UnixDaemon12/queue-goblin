package server

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/auth"
)

// The one-time setup code. New makes it while no admin password exists.
// It works for SetupCodeLifetime from when it was made; then the sweep
// (SweepSetupCode, on serve's timer, never a request) puts a fresh one in
// its place, and serve prints the fresh one in the log. Once serve listens
// (PublishSetupCode) the current code is also kept in SetupCodePath, mode
// 0600, for `queue-goblin setup-code`. Setup closing, serve stopping and a start
// with an admin password set each remove that file.

// SetupCodeLifetime is how long a setup code works after it was made. A
// constant, not a setting.
const SetupCodeLifetime = 60 * time.Minute

// MaxSetupCodeFile is the most a setup code file may hold: one code and a
// line break, with room to spare.
const MaxSetupCodeFile = 256

// SetupCodePath is where the setup code is kept in a data directory.
func SetupCodePath(dataDir string) string { return filepath.Join(dataDir, "setup-code") }

// writeSetupFile replaces the setup code file: a temporary file made 0600
// in the same directory, then renamed. A test makes it fail.
var writeSetupFile = auth.WriteFileAtomic

// errNotPlain is a setup code file that is not a regular file within
// MaxSetupCodeFile bytes.
var errNotPlain = errors.New("not a plain setup code file")

// ReadSetupCodeFile reads a setup code file as both the server and
// `queue-goblin setup-code` do: opened without following a link (Queue Goblin writes a
// plain file there) and without waiting (a named pipe there would otherwise
// hold the lock every request needs), then judged by the open file: only a
// regular file of at most MaxSetupCodeFile bytes is read. The FileInfo is
// the open file's, nil when it could not be opened. A missing file gives an
// error that matches fs.ErrNotExist.
func ReadSetupCodeFile(path string) ([]byte, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > MaxSetupCodeFile {
		return nil, fi, errNotPlain
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxSetupCodeFile+1))
	if err != nil {
		return nil, fi, err
	}
	if len(b) > MaxSetupCodeFile {
		clear(b)
		return nil, fi, errNotPlain
	}
	return b, fi, nil
}

// setupExpiredLocked reports whether the current code is SetupCodeLifetime
// old. Such a code is refused as a wrong one until the sweep replaces it.
func (s *Server) setupExpiredLocked() bool {
	return s.deps.Now().Sub(s.setupMade) >= SetupCodeLifetime
}

// PublishSetupCode is for serve, once it listens: while setup is open it
// writes the current code to its file and returns it, for the log line;
// once setup is over it returns "". From then on the sweep keeps the file
// current.
func (s *Server) PublishSetupCode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reloadHashLocked() != adminNone {
		return ""
	}
	s.published = true
	s.writeSetupFileLocked()
	return s.setupToken
}

// SweepSetupCode is the setup code's timer work; serve runs it every few
// seconds while setup is open, and never on a request. It notices a
// password set with `queue-goblin passwd` (setup closes and the file goes),
// replaces a code that is SetupCodeLifetime old, and writes the file when
// it does not hold the current code yet (a new code, or a write that
// failed). It returns the fresh code when it made one, for serve to print,
// and whether setup is still open: once it is not, serve stops calling.
func (s *Server) SweepSetupCode() (fresh string, open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reloadHashLocked() != adminNone {
		return "", false
	}
	if s.setupExpiredLocked() {
		s.setupToken, s.setupMade = auth.Token(16), s.deps.Now()
		fresh = s.setupToken
	}
	if s.published && s.fileCode != s.setupToken {
		s.writeSetupFileLocked()
	}
	return fresh, true
}

// CloseSetupCode is for serve's stop, once the HTTP server has stopped:
// setup ends in this process, so its code dies with it, and the file goes
// if it holds this process's own code. A Queue Goblin that stops after another
// one started on the same data directory leaves that one's file.
func (s *Server) CloseSetupCode() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published = false
	s.closeSetupLocked()
}

// closeSetupLocked ends setup: the code stops working at once, and the
// file goes if it holds this process's own code.
func (s *Server) closeSetupLocked() {
	s.setupToken = ""
	s.removeOwnSetupFileLocked()
}

// writeSetupFileLocked writes the current code to its file. A failure is
// logged once until a write works again, which is logged once too; the
// sweep tries again. A code of ours that is no longer current must not
// stay readable, so when the write of a new code fails, the old code's
// file goes. Only the path is ever logged.
func (s *Server) writeSetupFileLocked() {
	path := SetupCodePath(s.cfg.DataDir)
	if err := writeSetupFile(path, []byte(s.setupToken+"\n")); err != nil {
		s.removeOwnSetupFileLocked()
		if !s.fileFailing {
			s.fileFailing = true
			s.deps.Logf("error", "cannot write the setup code file %s (%v), so queue-goblin setup-code cannot show the code; the code in this log works. Queue Goblin keeps trying and says when it works", path, err)
		}
		return
	}
	s.fileCode = s.setupToken
	if s.fileFailing {
		s.fileFailing = false
		s.deps.Logf("info", "the setup code file %s is written again", path)
	}
}

// removeOwnSetupFileLocked removes the setup code file when it holds the
// code this process last wrote there, and forgets that code.
func (s *Server) removeOwnSetupFileLocked() {
	if s.fileCode == "" {
		return
	}
	path := SetupCodePath(s.cfg.DataDir)
	b, _, err := ReadSetupCodeFile(path)
	if err == nil && auth.Equal(string(b), s.fileCode+"\n") {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.deps.Logf("warn", "cannot remove the setup code file %s (%v); the code in it no longer works", path, err)
		}
	}
	clear(b)
	s.fileCode = ""
}

// removeLeftoverSetupFile removes a setup code file left by an earlier run
// (one stopped without its clean stop). New calls it when a password file
// exists, loadable or not: setup is over, so no code in the file can work,
// whichever process wrote it.
func (s *Server) removeLeftoverSetupFile() {
	path := SetupCodePath(s.cfg.DataDir)
	switch err := os.Remove(path); {
	case err == nil:
		s.deps.Logf("info", "removed the setup code file %s left from an earlier run; setup is over", path)
	case !errors.Is(err, fs.ErrNotExist):
		s.deps.Logf("warn", "cannot remove the setup code file %s (%v); setup is over, so the code in it does not work", path, err)
	}
}
