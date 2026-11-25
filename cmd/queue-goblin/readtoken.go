package main

import (
	"errors"
	"slices"
	"strings"
	"unicode"
)

// The read token's strength check at start-up. Length alone lets through
// tokens that are long but easy to guess, so checkReadToken also refuses
// tokens with few different characters, a long run of one character, a
// straight run (abcd, 4321) of half the token or more, one short pattern
// repeated, more than half the token in parts of 5 or more characters
// written twice, also in another case or backwards (passwordpassword1,
// word-x-WORD, word-drow), more than half the token following from
// repeats, copies, runs and keyboard rows (predictable), or more than half
// the token the same as the character a fixed distance before it, case
// ignored (word1word2word3).
//
// A random token essentially never trips these. In three runs of 5 million
// tokens from each of `openssl rand -hex 24`, `-base64 32`, `-base64 18`,
// `-hex 16` and `-hex 12` (crypto/rand bytes in the same shape, in a
// simulation kept with the tests), none of `-hex 24`, `-base64 32` or `-base64 18`
// was refused. 3 of the 15 million `-hex 16` were (2, 1 and 0 a run) and
// 15 of the 15 million `-hex 12` (3, 8 and 4), about 1 in a million: 14
// for a part written twice or backwards, 1 as predictable. The most seen in
// those runs (maxima of a sample, not limits; more than 50% is refused):
// written twice 42% for `-hex 24`, 27% for `-base64 32` and 50% for
// `-base64 18`; predictable 27%, 20% and 33%; the same as a fixed distance
// before 31%, 23% and 33%. The longest run of one character was 9
// (`-hex 24`; 10 is refused), the fewest different characters 6 (`-hex 12`;
// 5 is refused), and none was one pattern repeated. 2000 tokens each from
// the system's `openssl rand -hex 24` and `-base64 32` all passed. The
// messages never hold the token.
const (
	minReadToken      = 24   // characters
	minTokenDistinct  = 6    // different characters
	maxTokenSameRun   = 9    // one character this many times in a row at most
	minTokenCopy      = 5    // characters: a shorter part written again does not count
	maxTokenCopyGap   = 1024 // characters back that copies looks for a copy
	tokenAdvice       = " (try: openssl rand -hex 24)"
	errTokenWeakStart = "QUEUE_GOBLIN_READ_TOKEN is too easy to guess: "
)

func checkReadToken(tok string) error {
	if len(tok) < minReadToken {
		return errors.New("QUEUE_GOBLIN_READ_TOKEN must be at least 24 characters" + tokenAdvice)
	}
	r := []rune(tok)
	distinct := map[rune]bool{}
	for _, c := range r {
		distinct[c] = true
	}
	switch {
	case len(distinct) < minTokenDistinct:
		return errors.New(errTokenWeakStart + "it uses fewer than 6 different characters. Make a random one" + tokenAdvice)
	case longestRun(r, 0) > maxTokenSameRun:
		return errors.New(errTokenWeakStart + "it repeats one character 10 or more times in a row. Make a random one" + tokenAdvice)
	case 2*max(longestRun(r, 1), longestRun(r, -1)) >= len(r):
		return errors.New(errTokenWeakStart + "half of it or more is a straight run such as abcd or 4321. Make a random one" + tokenAdvice)
	case repeats(r):
		return errors.New(errTokenWeakStart + "it is one short pattern repeated. Make a random one" + tokenAdvice)
	}
	again, both, most := copies(r)
	switch {
	case 2*count(both) > len(r):
		return errors.New(errTokenWeakStart + "more than half of it is a part written twice or more, such as a word typed again or backwards. Make a random one" + tokenAdvice)
	case 2*predictable(r, again) > len(r):
		return errors.New(errTokenWeakStart + "more than half of it follows from repeats, parts typed again, runs such as abcd, or keyboard rows. Make a random one" + tokenAdvice)
	case 2*most > len(r):
		return errors.New(errTokenWeakStart + "more than half of it is a pattern repeated with small differences, such as a word typed again with another number. Make a random one" + tokenAdvice)
	}
	return nil
}

// predictable counts the characters of r that follow from the ones before
// them inside a stretch, 4 characters or longer, of one character repeated
// (aaaa), a pattern of 2 to 4 characters repeated three times (ababab,
// abcabcabc), a straight run (abcd, 4321), or a walk along a keyboard row
// (qwer, lkjh), and every copy of a part of 5 or more characters written
// again, forwards or backwards (again, from copies). The start of each
// stretch (its first character, or its first copy of the pattern or part)
// does not count. Several such stretches can each be short of the rules
// above and still make up most of a token.
func predictable(r []rune, again []bool) int {
	follows := slices.Clone(again)
	// mark finds each stretch r[i-from : j] in which match holds for every
	// index from i to j-1 and, if it is at least least characters long,
	// marks i to j-1.
	mark := func(from, least int, match func(i int) bool) {
		for i := from; i < len(r); {
			j := i
			for j < len(r) && match(j) {
				j++
			}
			if j-(i-from) >= least {
				for k := i; k < j; k++ {
					follows[k] = true
				}
			}
			i = j + 1
		}
	}
	for p := 1; p <= 4; p++ {
		mark(p, max(4, 3*p), func(i int) bool { return r[i] == r[i-p] })
	}
	mark(1, 4, func(i int) bool { return r[i]-r[i-1] == 1 })
	mark(1, 4, func(i int) bool { return r[i]-r[i-1] == -1 })
	mark(1, 4, func(i int) bool { return keyNeighbours(r[i-1], r[i]) })
	return count(follows)
}

// copies compares each character of r with the one p places before it, for
// p from 1 to 1024, ignoring case. It finds each stretch of 5 or more
// characters that is the same as the stretch p characters before it, for p
// of 5 or more: a word typed again, with or without something between
// (passwordpassword1, word-x-word, Word-WORD), or a pattern of 5 or more
// characters repeated (abcdeabcdeabcde). It also finds each part of 5 or more
// characters written again backwards (word-drow). It marks the copies in
// again, and the copies and the parts they copy in both. Shorter patterns
// are predictable's. most is the largest number of characters that are the
// same as the one p before, for any one p: a pattern repeated with one
// character different each time (word1word2word3) has no stretch of 5
// written again, but most of it is the same as the character a pattern's
// length before. A copy more than 1024 characters back leaves over 1024
// characters before it, and the limit keeps the check quick for a token as
// long as an environment variable can hold.
func copies(r []rune) (again, both []bool, most int) {
	low := make([]rune, len(r))
	for i, c := range r {
		low[i] = unicode.ToLower(c)
	}
	again, both = make([]bool, len(r)), make([]bool, len(r))
	for p := 1; p <= min(len(r)-1, maxTokenCopyGap); p++ {
		same := 0
		for i := p; i < len(r); {
			j := i
			for j < len(r) && low[j] == low[j-p] {
				j++
			}
			same += j - i
			if p >= minTokenCopy && j-i >= minTokenCopy {
				for k := i; k < j; k++ {
					again[k], both[k], both[k-p] = true, true, true
				}
			}
			i = j + 1
		}
		most = max(most, same)
	}
	// Backwards: for each s, the pairs i < j with i+j = s that are at most
	// 1024 apart. A stretch of 5 or more such pairs in a row (i going up, j
	// down) whose two characters are the same is a part written backwards.
	for s := 1; s <= 2*len(r)-3; s++ {
		hi := (s - 1) / 2
		for i := max(0, s-len(r)+1, (s-maxTokenCopyGap+1)/2); i <= hi; {
			j := i
			for j <= hi && low[j] == low[s-j] {
				j++
			}
			if j-i >= minTokenCopy {
				for k := i; k < j; k++ {
					again[s-k], both[k], both[s-k] = true, true, true
				}
			}
			i = j + 1
		}
	}
	return again, both, most
}

// count is the number of true values in marks.
func count(marks []bool) int {
	n := 0
	for _, m := range marks {
		if m {
			n++
		}
	}
	return n
}

// keyboardRows are the rows of a US keyboard, unshifted.
var keyboardRows = []string{"1234567890", "qwertyuiop", "asdfghjkl", "zxcvbnm"}

// keyNeighbours reports whether a and b are next to each other on one
// keyboard row, either way round, ignoring case.
func keyNeighbours(a, b rune) bool {
	a, b = unicode.ToLower(a), unicode.ToLower(b)
	for _, row := range keyboardRows {
		i, j := strings.IndexRune(row, a), strings.IndexRune(row, b)
		if i >= 0 && j >= 0 && (i-j == 1 || j-i == 1) {
			return true
		}
	}
	return false
}

// longestRun is the longest stretch of r in which each character is the one
// before it plus step: one character repeated for step 0, a sequence such
// as abcd for 1, or 4321 for -1.
func longestRun(r []rune, step rune) int {
	best, cur := 1, 1
	for i := 1; i < len(r); i++ {
		if r[i]-r[i-1] == step {
			cur++
			best = max(best, cur)
		} else {
			cur = 1
		}
	}
	return best
}

// repeats reports whether r is a pattern of at most half its length
// repeated, the last copy possibly cut short (abcabcab).
func repeats(r []rune) bool {
	for p := 1; 2*p <= len(r); p++ {
		same := true
		for i := p; i < len(r) && same; i++ {
			same = r[i] == r[i-p]
		}
		if same {
			return true
		}
	}
	return false
}
