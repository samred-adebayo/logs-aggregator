package logline

import "strings"

// The rule below is written by hand, without regular expressions or a JSON
// parser, so that it allocates nothing. docs/ARCHITECTURE.md says it in words.

// textLimit is how much of a line that is not JSON counts: a level counts if
// it starts within these bytes. textSlack is room to read the end of one that
// does.
const (
	textLimit = 200
	textSlack = 64
)

var (
	levelFields = []string{"level", "lvl", "severity", "loglevel", "levelname", "log.level"}
	errorLevels = []string{"error", "err", "fatal", "critical", "crit", "panic", "alert", "emergency", "emerg"}
	// otherLevels are known only so that an earlier one can decide "no".
	otherLevels = []string{"trace", "trc", "debug", "dbg", "info", "inf", "information", "notice", "warn", "wrn", "warning"}
	crashStarts = []string{"Traceback (most recent call last):", "fatal error:", "Exception in thread "}
)

type level int

const (
	unknownLevel level = iota
	errorLevel
	otherLevel
)

// IsError says whether a line's text reports an error. In a JSON line only a
// level field of the outermost object counts. In any other line the first level
// found in its start decides, and a crash at its start counts unless a level
// there says otherwise.
func IsError(text string) bool {
	if t := trimSpace(text); strings.HasPrefix(t, "{") {
		if rest := trimSpace(t[1:]); strings.HasPrefix(rest, `"`) || strings.HasPrefix(rest, "}") {
			return jsonIsError(t)
		}
	}
	return textIsError(text)
}

// jsonIsError reads an object up to its first level field with a known value.
// Keys and values are compared as written, without decoding escapes.
func jsonIsError(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{', '[':
			depth++
		case '}', ']':
			if depth--; depth == 0 {
				return false
			}
		case '"':
			end := stringEnd(s, i)
			if end < 0 {
				return false
			}
			key := s[i+1 : end]
			i = end
			if depth != 1 || !oneOf(key, levelFields) {
				continue
			}
			value, isKey := strings.CutPrefix(trimSpace(s[end+1:]), ":")
			if !isKey {
				continue
			}
			switch jsonLevel(key, trimSpace(value)) {
			case errorLevel:
				return true
			case otherLevel:
				return false
			}
		}
	}
	return false
}

// jsonLevel reads the value of a level field. A value that is cut off is unknown.
func jsonLevel(key, value string) level {
	if strings.HasPrefix(value, `"`) {
		if end := stringEnd(value, 0); end >= 0 {
			return levelOf(value[1:end])
		}
		return unknownLevel
	}
	// pino and bunyan write error as 50 and fatal as 60. What follows shows
	// that the number is complete.
	if len(value) > 2 && (value[:2] == "50" || value[:2] == "60") &&
		strings.IndexByte(",} \t\r\n", value[2]) >= 0 && strings.EqualFold(key, "level") {
		return errorLevel
	}
	return unknownLevel
}

// textIsError looks for a level or a crash in the start of a line.
func textIsError(s string) bool {
	s = s[:min(len(s), textLimit+textSlack)]
	boundary := true // a word that starts here stands alone on its left
	spaced := true   // a space, a tab, a colour code or nothing is before here
	first := true    // only timestamps are before here
	for i := 0; i < len(s) && i < textLimit; {
		if n := colour(s[i:]); n > 0 {
			i += n
			boundary, spaced = true, true
			continue
		}
		c := s[i]
		// start marks the first word after any timestamp.
		start := first && spaced && c != ' ' && c != '\t' && !isTimestamp(s[i:])
		if start {
			first = false
			if word, after := letters(s, i); strings.HasPrefix(s[skipColour(s, after):], ":") {
				if l := levelOf(word); l != unknownLevel {
					return l == errorLevel
				}
			}
		}
		if c == '"' {
			end := stringEnd(s, i)
			if end < 0 {
				return false
			}
			i = end + 1
			boundary, spaced = false, false
			continue
		}
		l := unknownLevel
		switch {
		case c == '[':
			l = bracketLevel(s, i)
		case boundary:
			if l = fieldLevel(s, i); l == unknownLevel {
				l = capitalLevel(s, i)
			}
		}
		if l != unknownLevel {
			return l == errorLevel
		}
		// A level at the start has decided by now, so a crash cannot overrule it.
		if start && isCrash(s[i:]) {
			return true
		}
		spaced = c == ' ' || c == '\t'
		boundary = spaced || strings.IndexByte("[(<|", c) >= 0
		i++
	}
	return false
}

// bracketLevel reads a level in square brackets, such as [error], at s[i].
func bracketLevel(s string, i int) level {
	word, after := letters(s, skipColour(s, i+1))
	if !strings.HasPrefix(s[skipColour(s, after):], "]") {
		return unknownLevel
	}
	return levelOf(word)
}

// fieldLevel reads a field such as level=error or level="error" at s[i].
func fieldLevel(s string, i int) level {
	end := i
	for end < len(s) && (isLetter(s[end]) || s[end] == '.') {
		end++
	}
	if !oneOf(s[i:end], levelFields) {
		return unknownLevel
	}
	j := skipColour(s, end)
	if j >= len(s) || s[j] != '=' {
		return unknownLevel
	}
	j = skipColour(s, j+1)
	quoted := j < len(s) && s[j] == '"'
	if quoted {
		j = skipColour(s, j+1)
	}
	word, after := letters(s, j)
	if quoted {
		if !strings.HasPrefix(s[skipColour(s, after):], `"`) {
			return unknownLevel
		}
	} else if !endsWord(s, after) {
		return unknownLevel
	}
	return levelOf(word)
}

// capitalLevel reads a level word in capitals that stands alone at s[i].
func capitalLevel(s string, i int) level {
	word, after := letters(s, i)
	for j := range len(word) {
		if word[j] < 'A' || word[j] > 'Z' {
			return unknownLevel
		}
	}
	if !endsWord(s, after) {
		return unknownLevel
	}
	return levelOf(word)
}

// isCrash says whether a crash report starts here.
func isCrash(s string) bool {
	for _, start := range crashStarts {
		if strings.HasPrefix(s, start) {
			return true
		}
	}
	end := 0
	for end < len(s) && strings.IndexByte(" \t\r\"\x1b", s[end]) < 0 {
		end++
	}
	return strings.HasSuffix(s[:end], "Error:") || strings.HasSuffix(s[:end], "Exception:")
}

// isTimestamp says whether the word that starts here is part of a timestamp: it
// starts with a digit, or with [ and a digit.
func isTimestamp(s string) bool {
	s = strings.TrimPrefix(s, "[")
	return s != "" && s[0] >= '0' && s[0] <= '9'
}

// endsWord says whether a word that ends before s[i] stands alone on its right.
func endsWord(s string, i int) bool {
	return i >= len(s) || strings.IndexByte(" \t\r])>|:,!", s[i]) >= 0 || colour(s[i:]) > 0
}

// letters returns the run of ASCII letters at s[i], and where it ends.
func letters(s string, i int) (string, int) {
	end := i
	for end < len(s) && isLetter(s[end]) {
		end++
	}
	return s[i:end], end
}

func isLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

func levelOf(word string) level {
	switch {
	case oneOf(word, errorLevels):
		return errorLevel
	case oneOf(word, otherLevels):
		return otherLevel
	}
	return unknownLevel
}

// oneOf says whether s is in the list, in any case.
func oneOf(s string, list []string) bool {
	for _, w := range list {
		if strings.EqualFold(s, w) {
			return true
		}
	}
	return false
}

// colour returns the length of the colour code that s starts with, or 0.
func colour(s string) int {
	if len(s) < 3 || s[0] != '\x1b' || s[1] != '[' {
		return 0
	}
	for i := 2; i < len(s); i++ {
		switch c := s[i]; {
		case c == 'm':
			return i + 1
		case c != ';' && c != ':' && (c < '0' || c > '9'):
			return 0
		}
	}
	return 0
}

// skipColour returns the index after any colour codes at s[i].
func skipColour(s string, i int) int {
	for i < len(s) {
		n := colour(s[i:])
		if n == 0 {
			break
		}
		i += n
	}
	return i
}

// stringEnd returns the index of the quote that closes the string opened at
// s[i], or -1. A quote after an odd number of backslashes is escaped.
func stringEnd(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		k := strings.IndexByte(s[j:], '"')
		if k < 0 {
			break
		}
		j += k
		slashes := 0
		for s[j-1-slashes] == '\\' {
			slashes++
		}
		if slashes%2 == 0 {
			return j
		}
	}
	return -1
}

func trimSpace(s string) string { return strings.TrimLeft(s, " \t\r\n") }
