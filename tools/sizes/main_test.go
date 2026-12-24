package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// write makes a file and the folders above it.
func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// page writes a web/dist with files of the given sizes and returns the checkout.
func page(t *testing.T, files map[string]int) string {
	t.Helper()
	dir := t.TempDir()
	for name, size := range files {
		write(t, filepath.Join(dir, "web", "dist", filepath.FromSlash(name)), make([]byte, size))
	}
	return dir
}

func wholePage() map[string]int {
	return map[string]int{
		"index.html":          1,
		"licenses.md":         2,
		"assets/app.js":       4,
		"assets/app.css":      8,
		"assets/OFL.txt":      16,
		"assets/a.woff2":      32,
		"assets/b.woff":       64,
		"assets/deeper/c.ttf": 128,
	}
}

func TestMeasurePage(t *testing.T) {
	got, err := measurePage(page(t, wholePage()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"page_total": 255, "page_app_js": 4, "page_app_css": 8, "page_fonts": 224}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	otf := wholePage()
	otf["assets/d.otf"] = 256
	got, err = measurePage(page(t, otf))
	if err != nil {
		t.Fatal(err)
	}
	if got["page_fonts"] != 480 || got["page_total"] != 511 {
		t.Errorf("with an .otf file: got %v", got)
	}

	for _, tc := range []struct {
		without []string
		key     string
		says    string
	}{
		{[]string{"assets/app.js"}, "page_app_js", "assets/app.js"},
		{[]string{"assets/app.css"}, "page_app_css", "assets/app.css"},
		{[]string{"assets/a.woff2", "assets/b.woff", "assets/deeper/c.ttf"}, "page_fonts", "font"},
	} {
		files := wholePage()
		for _, name := range tc.without {
			delete(files, name)
		}
		got, err := measurePage(page(t, files))
		if err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("without %v: error %v, want one about %s", tc.without, err, tc.says)
		}
		if n, ok := got[tc.key]; ok {
			t.Errorf("without %v: %s is %d, want it left out", tc.without, tc.key, n)
		}
		// The rest is still measured, for the comparison with main.
		if got["page_total"] == 0 {
			t.Errorf("without %v: no page_total", tc.without)
		}
	}

	if got, err := measurePage(t.TempDir()); err == nil || len(got) != 0 {
		t.Errorf("no web/dist: got %v, %v; want only an error", got, err)
	}
}

type entry struct {
	name string
	size int
}

func layer(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(e.size), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(make([]byte, e.size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func blob(t *testing.T, dir string, data []byte) descriptor {
	t.Helper()
	hex := fmt.Sprintf("%x", sha256.Sum256(data))
	write(t, filepath.Join(dir, "blobs", "sha256", hex), data)
	return descriptor{Digest: "sha256:" + hex, Size: int64(len(data))}
}

func toJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const (
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	configSize   = 100
)

// image writes an OCI layout with these layers. It returns the folder, the
// image's size and the manifest's descriptor.
func image(t *testing.T, layers ...[]byte) (string, int64, descriptor) {
	t.Helper()
	dir := t.TempDir()
	config := blob(t, dir, make([]byte, configSize))
	total := config.Size
	var list []descriptor
	for _, l := range layers {
		d := blob(t, dir, l)
		total += d.Size
		list = append(list, d)
	}
	manifest := blob(t, dir, toJSON(t, map[string]any{"schemaVersion": 2, "config": config, "layers": list}))
	manifest.MediaType = manifestType
	index(t, dir, manifest)
	return dir, total, manifest
}

func index(t *testing.T, dir string, manifests ...descriptor) {
	t.Helper()
	write(t, filepath.Join(dir, "index.json"), toJSON(t, map[string]any{"schemaVersion": 2, "manifests": manifests}))
}

func TestMeasureImage(t *testing.T) {
	base := layer(t, entry{"etc/passwd", 10})
	program := layer(t, entry{"usr/local/bin/hub.old", 9}, entry{"usr/local/bin/hub", 5000})

	dir, total, _ := image(t, base, program)
	got, binary, err := measureImage(dir, "hub")
	if err != nil {
		t.Fatal(err)
	}
	if got != total || binary != 5000 {
		t.Errorf("got image %d and binary %d, want %d and 5000", got, binary, total)
	}

	for _, name := range []string{"usr/local/bin/hub", "./usr/local/bin/hub", "/usr/local/bin/hub"} {
		dir, _, _ = image(t, layer(t, entry{name, 7000}), layer(t, entry{name, 30}))
		if _, binary, err = measureImage(dir, "hub"); err != nil || binary != 30 {
			t.Errorf("%s in two layers: got %d, %v; want the later one, 30", name, binary, err)
		}
	}

	dir, _, _ = image(t, base, program)
	if _, _, err := measureImage(dir, "agent"); err == nil || !strings.Contains(err.Error(), "usr/local/bin/agent") {
		t.Errorf("no such program: error %v", err)
	}

	index(t, dir)
	if _, _, err := measureImage(dir, "hub"); err == nil || !strings.Contains(err.Error(), "0 manifests") {
		t.Errorf("no manifest: error %v", err)
	}
	dir, _, manifest := image(t, base, program)
	index(t, dir, manifest, manifest)
	if _, _, err := measureImage(dir, "hub"); err == nil || !strings.Contains(err.Error(), "2 manifests") {
		t.Errorf("two manifests: error %v", err)
	}
	nested := manifest
	nested.MediaType = "application/vnd.oci.image.index.v1+json"
	index(t, dir, nested)
	if _, _, err := measureImage(dir, "hub"); err == nil || !strings.Contains(err.Error(), "image manifest") {
		t.Errorf("an index inside the index: error %v", err)
	}

	dir, _, _ = image(t, base, program)
	if err := os.Remove(filepath.Join(dir, "blobs", "sha256", fmt.Sprintf("%x", sha256.Sum256(base)))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := measureImage(dir, "hub"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing blob: error %v", err)
	}

	dir, _, _ = image(t, []byte("not compressed at all"), program)
	if _, _, err := measureImage(dir, "hub"); !errors.Is(err, gzip.ErrHeader) {
		t.Errorf("a layer that is not gzip: error %v", err)
	}

	if _, _, err := measureImage(t.TempDir(), "hub"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no index.json: error %v", err)
	}
}

func TestBuildCommand(t *testing.T) {
	for _, program := range []string{"hub", "agent"} {
		got := buildCommand(program, "/tmp/out", "/some/checkout")
		want := []string{
			"docker", "buildx", "build",
			"--platform", "linux/amd64",
			"--target", program,
			"--build-arg", "VERSION=v0.0.0",
			"--provenance=false",
			"--output", "type=oci,tar=false,dest=/tmp/out",
			"/some/checkout",
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", program, got, want)
		}
	}
}

var eightKeys = []string{"hub_binary", "agent_binary", "hub_image", "agent_image", "page_total", "page_app_js", "page_app_css", "page_fonts"}

// all gives every one of the eight numbers the same value.
func all(n int64) map[string]int64 {
	m := map[string]int64{}
	for _, key := range eightKeys {
		m[key] = n
	}
	return m
}

func budgetsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "budgets.json")
	write(t, path, []byte(content))
	return path
}

func sizeBytes(t *testing.T, sizes any) string {
	t.Helper()
	return string(toJSON(t, map[string]any{"size_bytes": sizes}))
}

func TestReadBudgets(t *testing.T) {
	got, err := readBudgets(budgetsFile(t, sizeBytes(t, all(1000))))
	if err != nil || !maps.Equal(got, all(1000)) {
		t.Errorf("valid: got %v, %v", got, err)
	}
	extra := `{"memory_bytes": {"hub": "any shape"}, ` + sizeBytes(t, all(1000))[1:]
	got, err = readBudgets(budgetsFile(t, extra))
	if err != nil || !maps.Equal(got, all(1000)) {
		t.Errorf("another group: got %v, %v", got, err)
	}

	missing, unknown, zero, negative := all(1000), all(1000), all(1000), all(1000)
	delete(missing, "page_fonts")
	unknown["hub_binray"] = 1
	zero["hub_image"] = 0
	negative["agent_image"] = -1
	for name, tc := range map[string]struct{ content, says string }{
		"a missing key":   {sizeBytes(t, missing), "page_fonts"},
		"an unknown key":  {sizeBytes(t, unknown), "hub_binray"},
		"zero":            {sizeBytes(t, zero), "hub_image"},
		"negative":        {sizeBytes(t, negative), "agent_image"},
		"a fraction":      {strings.Replace(sizeBytes(t, all(1000)), "1000", "1000.5", 1), "1000.5"},
		"no size_bytes":   {`{"memory_bytes": {}}`, "size_bytes"},
		"null size_bytes": {`{"size_bytes": null}`, "agent_binary"},
		"broken JSON":     {`{"size_bytes": {`, "JSON"},
	} {
		path := budgetsFile(t, tc.content)
		_, err := readBudgets(path)
		if err == nil || !strings.Contains(err.Error(), tc.says) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: error %v, want one naming the file and %q", name, err, tc.says)
		}
	}

	if _, err := readBudgets(filepath.Join(t.TempDir(), "none.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no file: error %v", err)
	}
}

// with returns a copy of m with one number changed.
func with(m map[string]int64, key string, n int64) map[string]int64 {
	m = maps.Clone(m)
	m[key] = n
	return m
}

func row(t *testing.T, table, label string) string {
	t.Helper()
	for line := range strings.Lines(table) {
		if strings.HasPrefix(line, "| "+label+" |") {
			return strings.TrimSuffix(line, "\n")
		}
	}
	t.Fatalf("no row for %s in:\n%s", label, table)
	return ""
}

func TestReport(t *testing.T) {
	budgets := all(20000)

	table, over := report(all(19999), nil, budgets, "main", "budgets.json")
	if len(over) != 0 {
		t.Errorf("under budget: %v", over)
	}
	if got, want := row(t, table, "hub binary"), "| hub binary | 19,999 | 20,000 | not compared |"; got != want {
		t.Errorf("no base: got %q, want %q", got, want)
	}
	if got := strings.Count(table, "\n"); got != 10 {
		t.Errorf("%d lines, want a header, a rule and eight rows:\n%s", got, table)
	}
	if !strings.HasPrefix(table, "| Bytes | Size | Budget | Change from main |\n") {
		t.Errorf("header:\n%s", table)
	}

	if _, over := report(all(20000), nil, budgets, "main", "budgets.json"); len(over) != 0 {
		t.Errorf("exactly at budget: %v", over)
	}

	_, over = report(with(all(100), "hub_binary", 20001), nil, budgets, "main", "budgets.json")
	want := []string{"hub binary is 20,001 bytes, over its budget of 20,000 by 1 (budgets.json: hub_binary)"}
	if !slices.Equal(over, want) {
		t.Errorf("one byte over: got %q, want %q", over, want)
	}

	two := with(with(all(100), "hub_binary", 21000), "page_fonts", 1_234_567)
	_, over = report(two, nil, budgets, "main", "low.json")
	want = []string{
		"hub binary is 21,000 bytes, over its budget of 20,000 by 1,000 (low.json: hub_binary)",
		"page fonts is 1,234,567 bytes, over its budget of 20,000 by 1,214,567 (low.json: page_fonts)",
	}
	if !slices.Equal(over, want) {
		t.Errorf("two over: got %q, want %q", over, want)
	}

	// The base differs from the budget, so a change taken from the budget would show.
	base := with(with(with(all(5000), "hub_binary", 4000), "agent_binary", 6500), "page_total", 1_005_000)
	delete(base, "page_app_js")
	table, over = report(all(5000), base, budgets, "release|1", "budgets.json")
	if len(over) != 0 {
		t.Errorf("with a base: %v", over)
	}
	for label, change := range map[string]string{
		"hub binary":   "+1,000",
		"agent binary": "-1,500",
		"hub image":    "0",
		"page total":   "-1,000,000",
		"page app.js":  "not measured",
	} {
		if got, want := row(t, table, label), "| "+label+" | 5,000 | 20,000 | "+change+" |"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if !strings.Contains(table, `Change from release\|1 |`) {
		t.Errorf("the base's name:\n%s", table)
	}
}

// fixed measures nothing: it answers with what it is given for each folder.
func fixed(now, base map[string]int64, baseErr error) measurer {
	return func(dir string) (map[string]int64, error) {
		if dir == "." {
			return now, nil
		}
		return base, baseErr
	}
}

func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestSummary(t *testing.T) {
	budgets := budgetsFile(t, sizeBytes(t, all(20000)))
	for name, tc := range map[string]struct {
		size int64
		code int
	}{"within budget": {100, 0}, "over budget": {30000, 1}} {
		summary := filepath.Join(t.TempDir(), "summary.md")
		write(t, summary, []byte("from an earlier step\n"))
		var stdout, stderr bytes.Buffer
		code := run([]string{"-budgets", budgets}, env(map[string]string{"GITHUB_STEP_SUMMARY": summary}),
			&stdout, &stderr, fixed(all(tc.size), nil, nil))
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d; %s", name, code, tc.code, &stderr)
		}
		data, err := os.ReadFile(summary)
		if err != nil {
			t.Fatal(err)
		}
		table, _ := report(all(tc.size), nil, all(20000), "main", budgets)
		if got, want := string(data), "from an earlier step\n\n"+table; got != want {
			t.Errorf("%s: summary is %q, want %q", name, got, want)
		}
		if !strings.HasPrefix(stdout.String(), table) {
			t.Errorf("%s: stdout is %q", name, &stdout)
		}
	}

	// A summary that can't be written is a failure, not a silent one.
	var stderr bytes.Buffer
	code := run([]string{"-budgets", budgets}, env(map[string]string{"GITHUB_STEP_SUMMARY": t.TempDir()}),
		io.Discard, &stderr, fixed(all(100), nil, nil))
	if code != 1 || stderr.Len() == 0 {
		t.Errorf("unwritable summary: exit %d, %q", code, &stderr)
	}
}

func TestRun(t *testing.T) {
	budgets := budgetsFile(t, sizeBytes(t, all(20000)))
	over := fixed(all(30000), all(30000), nil)

	var stdout bytes.Buffer
	if code := run([]string{"-budgets", budgets}, env(nil), &stdout, io.Discard, over); code != 1 {
		t.Errorf("over budget: exit %d", code)
	}
	if !strings.Contains(stdout.String(), "\nhub binary is 30,000 bytes") || strings.Contains(stdout.String(), "::") {
		t.Errorf("outside GitHub Actions: %q", &stdout)
	}

	stdout.Reset()
	actions := env(map[string]string{"GITHUB_ACTIONS": "true"})
	run([]string{"-budgets", budgets}, actions, &stdout, io.Discard, over)
	if got := strings.Count(stdout.String(), "\n::error::"); got != 8 {
		t.Errorf("in GitHub Actions: %d error lines, want 8: %q", got, &stdout)
	}

	// main can't be measured: a warning, and the budgets still decide.
	stdout.Reset()
	var stderr bytes.Buffer
	code := run([]string{"-budgets", budgets, "-base", "elsewhere", "-base-name", "trunk"}, actions,
		&stdout, &stderr, fixed(all(100), map[string]int64{}, errors.New("no app.js\nat all")))
	if code != 0 {
		t.Errorf("base can't be measured: exit %d", code)
	}
	if got, want := stderr.String(), "::warning::can't measure all of trunk: no app.js at all\n"; got != want {
		t.Errorf("warning %q, want %q", got, want)
	}
	if got := strings.Count(stdout.String(), "| not measured |"); got != 8 {
		t.Errorf("%d rows say not measured:\n%s", got, &stdout)
	}

	// The current folder can't be measured.
	stderr.Reset()
	code = run([]string{"-budgets", budgets}, env(nil), io.Discard, &stderr,
		func(string) (map[string]int64, error) { return nil, errors.New("docker said no") })
	if code != 1 || !strings.Contains(stderr.String(), "docker said no") {
		t.Errorf("can't measure: exit %d, %q", code, &stderr)
	}

	never := func(string) (map[string]int64, error) {
		t.Error("measured despite bad arguments")
		return nil, nil
	}
	for _, args := range [][]string{
		{"-nonsense"},
		{"-budgets", budgets, "stray"},
		{"-budgets", filepath.Join(t.TempDir(), "none.json")},
		{"-budgets", budgetsFile(t, "{}")},
	} {
		if code := run(args, env(nil), io.Discard, io.Discard, never); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}
