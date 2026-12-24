// Command sizes measures what a release ships, and fails when a number is over its budget in
// budgets.json: both images, built with the repository's Dockerfile for linux/amd64, the
// program inside each, and the page's files. With -base it also shows the change from
// another checkout. It runs from the repository's folder; CI's `sizes` job runs it too.
package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// numbers are what is measured, in the order of the table. A key names the number
// in budgets.json.
var numbers = []struct{ key, label string }{
	{"hub_binary", "hub binary"},
	{"agent_binary", "agent binary"},
	{"hub_image", "hub image"},
	{"agent_image", "agent image"},
	{"page_total", "page total"},
	{"page_app_js", "page app.js"},
	{"page_app_css", "page app.css"},
	{"page_fonts", "page fonts"},
}

// measurePage measures the page in the checkout at dir: the files the hub embeds, as
// they are committed. A file that should be there and is not leaves its number out
// and gives an error; the other numbers are still returned.
func measurePage(dir string) (map[string]int64, error) {
	root := filepath.Join(dir, "web", "dist")
	files := map[string]int64{}
	var total, fonts int64
	fontFiles := 0
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)] = info.Size()
		total += info.Size()
		switch filepath.Ext(name) {
		case ".woff2", ".woff", ".ttf", ".otf":
			fonts += info.Size()
			fontFiles++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{"page_total": total}
	var missing []error
	for key, name := range map[string]string{"page_app_js": "assets/app.js", "page_app_css": "assets/app.css"} {
		if size, ok := files[name]; ok {
			sizes[key] = size
		} else {
			missing = append(missing, fmt.Errorf("%s has no %s", root, name))
		}
	}
	if fontFiles > 0 {
		sizes["page_fonts"] = fonts
	} else {
		missing = append(missing, fmt.Errorf("%s has no font file", root))
	}
	return sizes, errors.Join(missing...)
}

// buildCommand is how one image is built: as the release builds it, for linux/amd64,
// into an OCI layout in the folder dest. Without provenance the layout holds the
// image and nothing else.
func buildCommand(program, dest, dir string) []string {
	return []string{
		"docker", "buildx", "build",
		"--platform", "linux/amd64",
		"--target", program,
		"--build-arg", "VERSION=v0.0.0",
		"--provenance=false",
		"--output", "type=oci,tar=false,dest=" + dest,
		dir,
	}
}

// buildAndMeasure builds one image of the checkout at dir and measures it. What
// Docker says goes to log.
func buildAndMeasure(program, dir string, log io.Writer) (image, binary int64, err error) {
	layout, err := os.MkdirTemp("", "sizes-"+program+"-")
	if err != nil {
		return 0, 0, err
	}
	defer os.RemoveAll(layout)
	args := buildCommand(program, layout, dir)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return 0, 0, fmt.Errorf("docker buildx build of the %s: %w", program, err)
	}
	return measureImage(layout, program)
}

// descriptor is how an OCI layout points at one of its blobs.
type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// measureImage reads the OCI layout in the folder layout, which holds one image. The
// image's size is its config and its layers, compressed: what a server downloads. The
// binary's size is that of usr/local/bin/<program> once the layers are unpacked.
func measureImage(layout, program string) (image, binary int64, err error) {
	var index struct {
		Manifests []descriptor `json:"manifests"`
	}
	if err := readJSON(filepath.Join(layout, "index.json"), &index); err != nil {
		return 0, 0, err
	}
	if n := len(index.Manifests); n != 1 {
		return 0, 0, fmt.Errorf("the %s build has %d manifests, want 1", program, n)
	}
	if t := index.Manifests[0].MediaType; !strings.HasSuffix(t, ".manifest.v1+json") && !strings.HasSuffix(t, ".manifest.v2+json") {
		return 0, 0, fmt.Errorf("the %s build holds %q, want an image manifest", program, t)
	}
	var manifest struct {
		Config descriptor   `json:"config"`
		Layers []descriptor `json:"layers"`
	}
	if err := readJSON(blobPath(layout, index.Manifests[0].Digest), &manifest); err != nil {
		return 0, 0, err
	}

	want := "usr/local/bin/" + program
	image, binary = manifest.Config.Size, -1
	for _, layer := range manifest.Layers {
		image += layer.Size
		size, err := sizeInLayer(blobPath(layout, layer.Digest), want)
		if err != nil {
			return 0, 0, fmt.Errorf("layer %s of the %s image: %w", layer.Digest, program, err)
		}
		if size >= 0 {
			binary = size // a later layer replaces an earlier one
		}
	}
	if binary < 0 {
		return 0, 0, fmt.Errorf("the %s image has no %s", program, want)
	}
	return image, binary, nil
}

// blobPath is where a layout keeps the blob with this digest, such as "sha256:0a1b…".
func blobPath(layout, digest string) string {
	algorithm, hex, _ := strings.Cut(digest, ":")
	return filepath.Join(layout, "blobs", filepath.Base(algorithm), filepath.Base(hex))
}

func readJSON(file string, v any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// sizeInLayer is the size of the file name in a gzipped tar layer, or -1 when the
// layer does not hold it.
func sizeInLayer(file, name string) (int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	size := int64(-1)
	for tr := tar.NewReader(zr); ; {
		header, err := tr.Next()
		if err == io.EOF {
			return size, nil
		}
		if err != nil {
			return 0, err
		}
		// Cleaned from "/", so that "usr/…", "./usr/…" and "/usr/…" are one name.
		if path.Clean("/"+header.Name) == "/"+name && header.Typeflag == tar.TypeReg {
			size = header.Size
		}
	}
}

// measurer gives the numbers of the checkout at dir. With an error, the map holds
// the numbers that could be measured.
type measurer func(dir string) (map[string]int64, error)

// measureCheckout measures a checkout, building its images with Docker.
func measureCheckout(log io.Writer) measurer {
	return func(dir string) (map[string]int64, error) {
		sizes, pageErr := measurePage(dir)
		if sizes == nil {
			sizes = map[string]int64{}
		}
		for _, program := range []string{"hub", "agent"} {
			image, binary, err := buildAndMeasure(program, dir, log)
			if err != nil {
				// The other build would most likely fail for the same reason.
				return sizes, errors.Join(pageErr, err)
			}
			sizes[program+"_image"], sizes[program+"_binary"] = image, binary
		}
		return sizes, pageErr
	}
}

// readBudgets reads the budgets under "size_bytes": one for each number, and no
// other. The file may hold other groups beside it.
func readBudgets(file string) (map[string]int64, error) {
	var groups map[string]json.RawMessage
	if err := readJSON(file, &groups); err != nil {
		return nil, err
	}
	group, ok := groups["size_bytes"]
	if !ok {
		return nil, fmt.Errorf("%s: no \"size_bytes\"", file)
	}
	var budgets map[string]int64
	if err := json.Unmarshal(group, &budgets); err != nil {
		return nil, fmt.Errorf("%s: size_bytes: %w", file, err)
	}
	var wrong []error
	known := map[string]bool{}
	for _, n := range numbers {
		known[n.key] = true
		if budget, ok := budgets[n.key]; !ok {
			wrong = append(wrong, fmt.Errorf("%s: size_bytes has no %s", file, n.key))
		} else if budget <= 0 {
			wrong = append(wrong, fmt.Errorf("%s: %s is %d, want a number of bytes above 0", file, n.key, budget))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(budgets)) {
		if !known[key] {
			wrong = append(wrong, fmt.Errorf("%s: size_bytes has the unknown key %q", file, key))
		}
	}
	return budgets, errors.Join(wrong...)
}

// report makes the table, in Markdown, and one sentence for each number that is over
// its budget. A nil base means that there is nothing to compare with.
func report(now, base, budgets map[string]int64, baseName, budgetsFile string) (table string, over []string) {
	var b strings.Builder
	fmt.Fprintf(&b, "| Bytes | Size | Budget | Change from %s |\n|---|---:|---:|---:|\n", strings.ReplaceAll(baseName, "|", `\|`))
	for _, n := range numbers {
		size, budget := now[n.key], budgets[n.key]
		var change string
		switch before, ok := base[n.key]; {
		case base == nil:
			change = "not compared"
		case !ok:
			change = "not measured"
		case size > before:
			change = "+" + commas(size-before)
		default:
			change = commas(size - before)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", n.label, commas(size), commas(budget), change)
		if size > budget {
			over = append(over, fmt.Sprintf("%s is %s bytes, over its budget of %s by %s (%s: %s)",
				n.label, commas(size), commas(budget), commas(size-budget), budgetsFile, n.key))
		}
	}
	return b.String(), over
}

// commas writes n with a comma between thousands.
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	digits := strings.TrimPrefix(s, "-")
	sign := s[:len(s)-len(digits)]
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return sign + digits
}

// appendFile adds text to the end of a file, after an empty line so that a table
// stays a table.
func appendFile(file, text string) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString("\n" + text)
	return errors.Join(err, f.Close())
}

// run is the program. It returns the exit code: 0 when every number fits its budget,
// 1 when one does not or the current folder can't be measured, and 2 for bad
// arguments or a bad budget file.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer, measure measurer) int {
	flags := flag.NewFlagSet("sizes", flag.ContinueOnError)
	flags.SetOutput(stderr)
	budgetsFile := flags.String("budgets", "budgets.json", "the file with the budgets")
	baseDir := flags.String("base", "", "a checkout to compare with")
	baseName := flags.String("base-name", "main", "what the table calls that checkout")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "sizes: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	// Read before the builds, which take a while.
	budgets, err := readBudgets(*budgetsFile)
	if err != nil {
		fmt.Fprintln(stderr, "sizes:", err)
		return 2
	}

	// In GitHub Actions these marks show a line on the pull request.
	var errorMark, warningMark string
	if getenv("GITHUB_ACTIONS") == "true" {
		errorMark, warningMark = "::error::", "::warning::"
	}

	now, err := measure(".")
	if err != nil {
		fmt.Fprintln(stderr, "sizes:", err)
		return 1
	}
	var base map[string]int64
	if *baseDir != "" {
		base, err = measure(*baseDir)
		if base == nil {
			base = map[string]int64{}
		}
		if err != nil {
			// The budgets still decide. A mark covers one line only.
			fmt.Fprintf(stderr, "%scan't measure all of %s: %s\n", warningMark, *baseName,
				strings.ReplaceAll(err.Error(), "\n", " "))
		}
	}

	table, over := report(now, base, budgets, *baseName, *budgetsFile)
	code := 0
	fmt.Fprint(stdout, table)
	if summary := getenv("GITHUB_STEP_SUMMARY"); summary != "" {
		if err := appendFile(summary, table); err != nil {
			fmt.Fprintln(stderr, "sizes: the summary:", err)
			code = 1
		}
	}
	if len(over) > 0 {
		fmt.Fprintln(stdout)
		code = 1
	}
	for _, line := range over {
		fmt.Fprintln(stdout, errorMark+line)
	}
	return code
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr, measureCheckout(os.Stderr)))
}
