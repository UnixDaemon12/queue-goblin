//go:build !unix

package server

// noFollow is not available off Unix; the open file is still judged.
const noFollow = 0
