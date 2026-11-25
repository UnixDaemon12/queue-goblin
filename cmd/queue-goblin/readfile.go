package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

var (
	errNotRegular = errors.New("not a regular file")
	errTooLarge   = errors.New("too large")
)

// readRegular reads a file Queue Goblin is given by path (a key file, the TLS
// certificate and key). It opens the path without waiting (O_NONBLOCK: an
// open of a named pipe for reading would wait for a writer), then judges
// the open file, not the path: only a regular file of at most limit bytes
// is read, so one swapped in after a look at the path is still refused.
// Links are followed. The FileInfo is the open file's.
func readRegular(path string, limit int64) ([]byte, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errNotRegular
	}
	if info.Size() > limit {
		return nil, nil, errTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > limit {
		clear(b)
		return nil, nil, errTooLarge
	}
	return b, info, nil
}

// maxTLSFile is the most a TLS certificate or key file may hold. A full
// chain is a few KiB.
const maxTLSFile = 1 << 20

// loadKeyPair is tls.LoadX509KeyPair, reading both files with readRegular:
// the certificate reloader reads them under the lock every TLS handshake
// needs, so a named pipe there must never be waited on.
func loadKeyPair(certFile, keyFile string) (tls.Certificate, error) {
	certPEM, err := readTLSFile("QUEUE_GOBLIN_TLS_CERT_FILE", certFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM, err := readTLSFile("QUEUE_GOBLIN_TLS_KEY_FILE", keyFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	defer clear(keyPEM)
	return tls.X509KeyPair(certPEM, keyPEM)
}

// readTLSFile reads one TLS file. Its errors name the setting, never the
// path (an open error would quote it).
func readTLSFile(setting, path string) ([]byte, error) {
	b, _, err := readRegular(path, maxTLSFile)
	switch {
	case errors.Is(err, errNotRegular):
		return nil, fmt.Errorf("%s is not a regular file", setting)
	case errors.Is(err, errTooLarge):
		return nil, fmt.Errorf("%s is larger than 1 MiB", setting)
	case err != nil:
		return nil, fmt.Errorf("cannot read %s", setting)
	}
	return b, nil
}
