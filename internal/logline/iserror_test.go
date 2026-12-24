package logline

import (
	"strings"
	"testing"
)

func TestIsError(t *testing.T) {
	// at puts ERROR at the byte with index n.
	at := func(n int) string { return strings.Repeat("x", n-1) + " ERROR" }
	for _, tc := range []struct {
		text string
		want bool
		why  string
	}{
		// The issue's lines that are errors.
		{`{"level":"error","msg":"x"}`, true, "a JSON level field"},
		{`{"severity":"CRITICAL"}`, true, "another field name, in capitals"},
		{`{"lvl":"fatal"}`, true, "another field name"},
		{`level=error msg="x"`, true, "a logfmt field"},
		{`ERROR payment failed`, true, "a level word in capitals"},
		{`2026-01-02T03:04:05Z [error] x`, true, "a level word in square brackets"},
		{`panic: runtime error`, true, "a level word with a colon, first"},
		{`Traceback (most recent call last):`, true, "a Python crash"},

		// Fields.
		{`{"LEVEL":"Error"}`, true, "names and words in any case"},
		{`{ "msg" : "x" , "level" : "error" }`, true, "spaces between the tokens"},
		{`{"level":50,"msg":"x"}`, true, "the number pino writes for error"},
		{`{"level":60}`, true, "the number pino writes for fatal"},
		{`{"log.level":"error"}`, true, "a field name with a dot"},
		{`{"level":"high","severity":"error"}`, true, "an unknown value is skipped"},
		{`  {"level":"error"}`, true, "JSON after leading spaces"},
		{`time="2026-01-02T03:04:05Z" level=error msg="x"`, true, "a logfmt field after another"},
		{`level="error"`, true, "a quoted logfmt value"},
		{"\x1b[36mlevel\x1b[0m=\x1b[31merror\x1b[0m", true, "a field in colour codes"},

		// Words.
		{`ERROR:root:x`, true, "Python's default format"},
		{`2026-01-02 03:04:05.123 UTC [57] ERROR:  x`, true, "PostgreSQL"},
		{`2026-01-02 03:04:05,123 - shop - ERROR - x`, true, "a level between dashes"},
		{`3:04PM ERR x`, true, "a short level word"},
		{`npm ERR! x`, true, "a level word with an exclamation mark"},
		{`ERROR`, true, "the word alone"},
		{"ERROR\r", true, "a carriage return ends the word"},
		{"\x1b[31mERROR\x1b[0m", true, "colour codes around the word"},
		{"[\x1b[31merror\x1b[0m] x", true, "colour codes inside brackets"},
		{`{shop} ERROR x`, true, "a brace that does not start JSON"},
		{at(199), true, "the word starts within 200 bytes and ends after them"},

		// Starts of lines.
		{`Error: x`, true, "Node's uncaught error"},
		{`2026/01/02 03:04:05 error: x`, true, "a level with a colon after a timestamp"},
		{`[03:04:05] error: x`, true, "a timestamp in brackets"},
		{`TypeError: x`, true, "an exception's name"},
		{`java.lang.IllegalStateException: x`, true, "a Java exception's name"},
		{`fatal error: x`, true, "a Go crash"},
		{`Exception in thread "main" x`, true, "a Java crash"},

		// The issue's lines that are not errors.
		{`retrying, no errors so far`, false, "the word in a sentence"},
		{`GET /errors 200`, false, "the word in a path"},
		{`error_count=0`, false, "the word in a field name"},
		{`{"level":"info","msg":"error page shown"}`, false, "the message does not count"},
		{`the cache is warm`, false, "an ordinary line, whichever stream it came on"},

		// Empty.
		{``, false, "the empty line"},
		{`   `, false, "spaces only"},
		{`{`, false, "a brace alone"},
		{`{}`, false, "an empty object"},

		// JSON.
		{`{"data":{"level":"error"}}`, false, "a nested level field"},
		{`{"items":[{"level":"error"}]}`, false, "a level field in an array"},
		{`{"msg":"level","x":"error"}`, false, "a value that is a field name"},
		{`{"msg":"\"level\":\"error\""}`, false, "a field written inside a string"},
		{`{"level":"info","severity":"error"}`, false, "the first level decides"},
		{`{"level":30}`, false, "the number pino writes for info"},
		{`{"level":500}`, false, "a number that only starts like 50"},
		{`{"severity":50}`, false, "numbers count in level only"},
		{`{"error":null}`, false, "error is not a level field"},
		{`{"a":1} {"level":"error"}`, false, "a field after the outermost object"},
		{`{"msg":"ERROR x"}`, false, "no text rule for JSON"},
		{`{"a":"x\`, false, "cut off after a backslash"},

		// Text.
		{`INFO retry after ERROR`, false, "the first level decides"},
		{`level=info msg="ERROR page"`, false, "the field decides, and quoted text is ignored"},
		{`msg="level=error" level=info`, false, "a field written inside quotes"},
		{`msg="say \"ERROR\" twice"`, false, "an escaped quote does not end the text in quotes"},
		{`msg="TypeError: x"`, false, "an exception's name in quotes"},
		{`x "never closed ERROR`, false, "the rest of a line after an open quote is ignored"},
		{`loglevels=error`, false, "not a level field's name"},
		{`ERROR_COUNT=0`, false, "the word does not stand alone"},
		{`GET /ERROR 200`, false, "the word is part of a path"},
		{`TERROR x`, false, "the word is the end of another"},
		{`WARN x`, false, "a warning"},
		{`warning: x`, false, "a warning with a colon"},
		{`the error: x`, false, "a level with a colon counts as the first word only"},
		{`WARNING:root:ValueError: x`, false, "a level at the start decides before an exception's name"},
		{`INFO:shop:TypeError: x`, false, "the same, with another logger's name"},
		{`[INFO]TypeError: x`, false, "a level in brackets at the start decides too"},
		{at(200), false, "the word starts after byte 200"},
		{"\xff\xfe\x80 \xc3", false, "bytes that are not UTF-8"},
		{"x \x1b[31", false, "a colour code cut off at the end"},

		// Known mistakes.
		{`0 ERROR lines found`, true, "known mistake: a count read as a level"},
		{`Error connecting to db`, false, "known mistake: no colon and no capitals"},
	} {
		if tc.why == "" {
			t.Errorf("%q: the case has no why", tc.text)
		}
		if got := IsError(tc.text); got != tc.want {
			t.Errorf("IsError(%q) = %t, want %t: %s", tc.text, got, tc.want, tc.why)
		}
	}
}

func TestIsErrorCutOff(t *testing.T) {
	for _, s := range []string{
		`{"level":"error","msg":"cut \"off\" \\ here"}`,
		`{"data":{"list":[1,{"level":"info"},"]}"]},"level":50}`,
		`{ "msg" : "\u0041\\\"" , "severity" : "fatal" }`,
		`{"a":{"b":[[{"c":"d\\"}]]},"lvl":"err"}`,
		"level=\"error\" msg=\"a \\\"b\\\"\" \x1b[31m[error]\x1b[0m",
	} {
		for i := range len(s) + 1 {
			IsError(s[:i])
		}
	}
	for s, want := range map[string]bool{
		`{"level":"error","msg":"cut`: true,
		`{"level":"err`:               false,
		`{"level":50`:                 false,
	} {
		if got := IsError(s); got != want {
			t.Errorf("IsError(%q) = %t, want %t", s, got, want)
		}
	}
}

// bigJSON is a JSON line of 4 MiB with the level last.
func bigJSON() string {
	const head, tail = `{"msg":"`, `","level":"error"}`
	return head + strings.Repeat("x", 4<<20-len(head)-len(tail)) + tail
}

func TestIsErrorAllocatesNothing(t *testing.T) {
	big := bigJSON()
	for name, s := range map[string]string{
		"request":    "GET /products 200 14ms",
		"long text":  strings.Repeat("an ordinary word ", 1000),
		"short JSON": `{"level":"error","msg":"x"}`,
		"4 MiB JSON": big,
		"cut off":    big[:len(big)-3],
		"deep":       strings.Repeat(`{"a":`, 4<<20/5),
	} {
		if n := testing.AllocsPerRun(10, func() { IsError(s) }); n != 0 {
			t.Errorf("%s: %v allocations", name, n)
		}
	}
}

func BenchmarkIsError(b *testing.B) {
	for _, tc := range []struct{ name, text string }{
		{"request", "GET /products 200 14ms"},
		{"long text", strings.Repeat("an ordinary word ", 1000)},
		{"json", `{"time":"2026-01-02T03:04:05Z","msg":"request done","status":200,"level":"info"}`},
		{"json 4 MiB", bigJSON()},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				IsError(tc.text)
			}
		})
	}
}
