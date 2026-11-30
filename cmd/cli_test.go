package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vflame6/leaker/internal/fakeapi"
	"github.com/vflame6/leaker/runner"
	"github.com/vflame6/leaker/runner/sources"
)

// The CLI tests run the leaker binary as a process, to check what only a
// process shows: exit codes, stdout against stderr, stdin and signals
// (signal_test.go). The binary is built once, by the first test that runs it.
var leakerBuild struct {
	once sync.Once
	dir  string
	bin  string
	err  error
}

// leakerBin returns the path of the leaker binary, building it on first use.
func leakerBin(t *testing.T) string {
	t.Helper()
	b := &leakerBuild
	b.once.Do(func() {
		if b.dir, b.err = os.MkdirTemp("", "leaker-cli-test"); b.err != nil {
			return
		}
		b.bin = filepath.Join(b.dir, "leaker")
		if runtime.GOOS == "windows" {
			b.bin += ".exe"
		}
		// -buildvcs=false keeps the version at "dev", as for any unreleased build.
		out, err := exec.Command("go", "build", "-buildvcs=false", "-o", b.bin, "..").CombinedOutput()
		if err != nil {
			b.err = fmt.Errorf("%w\n%s", err, out)
		}
	})
	if b.err != nil {
		t.Fatalf("building leaker: %v", b.err)
	}
	return b.bin
}

// TestMain removes the binary the CLI tests built.
func TestMain(m *testing.M) {
	code := m.Run()
	if leakerBuild.dir != "" {
		_ = os.RemoveAll(leakerBuild.dir)
	}
	os.Exit(code)
}

func TestRootVersionCommandPrintsVersion(t *testing.T) {
	result := runLeaker(t, "--version")
	if result.code != 0 {
		t.Fatalf("leaker --version exited %d\nstdout:\n%s\nstderr:\n%s", result.code, result.stdout, result.stderr)
	}
	if strings.TrimSpace(result.stdout) != "dev" {
		t.Fatalf("expected dev version output, got stdout=%q stderr=%q", result.stdout, result.stderr)
	}
}

func TestRootHelpCommandShowsUsageWithoutBanner(t *testing.T) {
	result := runLeaker(t, "--help")
	if result.code != 0 {
		t.Fatalf("leaker --help exited %d\nstdout:\n%s\nstderr:\n%s", result.code, result.stdout, result.stderr)
	}
	if !strings.Contains(result.stdout, "Usage: leaker <command> [flags]") {
		t.Fatalf("expected root usage in help output, got stdout=%q", result.stdout)
	}
	if strings.Contains(result.stdout, "Made by") {
		t.Fatalf("did not expect banner in help output, got stdout=%q", result.stdout)
	}
}

// TestCLI_SourcesCommandListsKeyStateTypesLimits: "leaker sources" shows, for
// every source, whether its key is set, what it can search and its limits.
func TestCLI_SourcesCommandListsKeyStateTypesLimits(t *testing.T) {
	keyed := sourcesWhere(t, 2, needsKey)
	config := filepath.Join(t.TempDir(), "keys.yaml")
	if err := os.WriteFile(config, []byte(keyed[0]+": [k1]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := runLeaker(t, "sources", "-p", config, "--no-color")
	if result.code != 0 {
		t.Fatalf("leaker sources exited %d\nstderr:\n%s", result.code, result.stderr)
	}
	rows := map[string]string{
		"SOURCE": `KEY +TYPES +INTERVAL +PAGE +MAX$`,
		keyed[0]: `configured `,
		keyed[1]: `missing `,
		"local":  `- +email username domain keyword phone +- +- +-$`,
	}
	for name, cells := range rows {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` +` + cells).MatchString(result.stdout) {
			t.Errorf("no %s row matching %q in:\n%s", name, cells, result.stdout)
		}
	}
	for _, s := range runner.NewSources() {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(s.Name()) + ` `).MatchString(result.stdout) {
			t.Errorf("no %s row in:\n%s", s.Name(), result.stdout)
		}
	}
	if strings.Contains(result.stdout+result.stderr, "Made by") {
		t.Error("the sources list prints no banner")
	}
}

// sourcesWhere names the first n sources that keep accepts and skips the test
// when fewer do. CLI tests choose sources by what they can do, never by name,
// and only where nothing is searched: "leaker sources" lists them, and a
// missing key or an unsupported type stops a run before any request. Every
// search in these tests uses the local source.
func sourcesWhere(t *testing.T, n int, keep func(sources.Source) bool) []string {
	t.Helper()
	var names []string
	for _, s := range runner.NewSources() {
		if keep(s) {
			names = append(names, s.Name())
		}
	}
	if len(names) < n {
		t.Skipf("fewer than %d sources fit", n)
	}
	return names[:n]
}

func needsKey(s sources.Source) bool { return s.NeedsKey() }

// TestCLI_LimitsMustBePositive: a zero or negative limit is a usage error.
func TestCLI_LimitsMustBePositive(t *testing.T) {
	for _, flag := range []string{"--max-results", "--max-requests", "--threads"} {
		result := runLeaker(t, "email", "jane@example.com", flag, "0", "--no-color")
		if result.code != 2 || !strings.Contains(result.stderr, flag) {
			t.Errorf("%s 0: exit code %d, want 2 and the flag named\nstderr:\n%s", flag, result.code, result.stderr)
		}
	}
}

// TestCLI_UsageErrorExitsTwo: kong's own usage errors use exit code 2 too.
func TestCLI_UsageErrorExitsTwo(t *testing.T) {
	result := runLeaker(t, "email", "--no-such-flag")
	if result.code != 2 {
		t.Fatalf("exit code %d, want 2\nstderr:\n%s", result.code, result.stderr)
	}
}

// TestCLI_NoKeyExitsTwo: sources named with -s but missing their keys stop the
// run with exit code 2, name the sources, and send nothing.
func TestCLI_NoKeyExitsTwo(t *testing.T) {
	keyed := sourcesWhere(t, 2, needsKey)
	proxy := fakeapi.NewProxy(t)
	result := runLeakerWith(t, cliOptions{
		args: []string{"email", "jane@example.com", "-s", strings.Join(keyed, ","), "--no-color"},
		env:  []string{"HTTPS_PROXY=" + proxy.URL, "HTTP_PROXY=" + proxy.URL},
	})
	if result.code != 2 {
		t.Fatalf("exit code %d, want 2\nstderr:\n%s", result.code, result.stderr)
	}
	for _, name := range keyed {
		if !strings.Contains(result.stderr, name) {
			t.Errorf("stderr does not name %s:\n%s", name, result.stderr)
		}
	}
	if strings.Contains(result.stderr+result.stdout, "Found 0 leaks") {
		t.Errorf("a search that did not run must not report 0 leaks:\n%s", result.stderr)
	}
	if hosts := proxy.Hosts(); len(hosts) != 0 {
		t.Errorf("no request may be sent, proxy saw %v", hosts)
	}
}

type cliOptions struct {
	args  []string
	env   []string // extra KEY=VALUE entries
	stdin io.Reader
	// configure runs on the command before it starts.
	configure func(cmd *exec.Cmd)
}

type commandResult struct {
	stdout string
	stderr string
	code   int
}

func runLeaker(t *testing.T, args ...string) commandResult {
	t.Helper()
	return runLeakerWith(t, cliOptions{args: args})
}

// runLeakerWith runs the binary with its config and DB in a temp dir and no
// proxy from the developer's environment.
func runLeakerWith(t *testing.T, opts cliOptions) commandResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, leakerBin(t), opts.args...)
	cmd.Env = append(testEnv(t), opts.env...)
	cmd.Stdin = opts.stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if opts.configure != nil {
		opts.configure(cmd)
	}

	err := cmd.Run()
	code := 0
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("running leaker: %v", err)
	}
	return commandResult{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// testEnv returns the environment for the binary: no proxy or leaker
// settings from the developer's shell, and private temp paths.
func testEnv(t *testing.T) []string {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "REQUEST_METHOD":
			continue
		}
		if strings.HasPrefix(name, "LEAKER_") {
			continue
		}
		env = append(env, kv)
	}
	dir := t.TempDir()
	return append(env,
		"LEAKER_DB="+filepath.Join(dir, "leaker.db"),
		"LEAKER_PROVIDER_CONFIG="+filepath.Join(dir, "provider-config.yaml"),
	)
}

// TestCLI_LocalRecordIsPrinted: a record in the local database is printed on
// stdout, as plain text and, with -j, as JSON that names its breach.
func TestCLI_LocalRecordIsPrinted(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "seed.db")
	db, err := runner.OpenLeakerDB(dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	record := sources.Result{Source: "seed", Email: "jane@example.com", Password: "hunter2", Database: "ExampleDB"}
	if err := db.Insert(&record); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	args := []string{"email", "jane@example.com", "-s", "local", "-q", "--no-write-db", "--db", dbPath}
	plain := runLeaker(t, args...)
	if want := "email:jane@example.com, password:hunter2\n"; plain.code != 0 || plain.stdout != want {
		t.Fatalf("exit %d, stdout %q, want %q\nstderr:\n%s", plain.code, plain.stdout, want, plain.stderr)
	}
	jsonRun := runLeaker(t, append(args, "-j")...)
	if !strings.Contains(jsonRun.stdout, `"database":"ExampleDB"`) {
		t.Errorf("JSON without -M lacks the database: %s", jsonRun.stdout)
	}
}

// TestCLI_NothingToSearchExitsTwo: invalid targets, an unsupported scan type
// or a blank key mean nothing was searched: exit 2.
func TestCLI_NothingToSearchExitsTwo(t *testing.T) {
	noEmail := sourcesWhere(t, 1, func(s sources.Source) bool { return !slices.Contains(s.Types(), sources.TypeEmail) })[0]
	keyed := sourcesWhere(t, 1, func(s sources.Source) bool { return s.NeedsKey() && s.Name() != noEmail })[0]
	config := filepath.Join(t.TempDir(), "keys.yaml")
	if err := os.WriteFile(config, []byte(noEmail+": [k]\n"+keyed+": ['']\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"email", "notanemail", "-s", "local"},
		{"phone", "abc", "-s", "local"},
		{"email", "jane@example.com", "-s", noEmail, "-p", config},
		{"email", "jane@example.com", "-s", keyed, "-p", config},
	} {
		if result := runLeaker(t, append(args, "--no-color")...); result.code != 2 {
			t.Errorf("leaker %s: exit code %d, want 2\nstderr:\n%s", strings.Join(args, " "), result.code, result.stderr)
		}
	}
}

// TestCLI_CompletionPrintsOnlyTheScript: the script goes to stdout without the
// banner, and printing it creates no config file.
func TestCLI_CompletionPrintsOnlyTheScript(t *testing.T) {
	config := filepath.Join(t.TempDir(), "provider-config.yaml")
	firstLines := map[string]string{
		"bash": "# bash completion for leaker",
		"zsh":  "#compdef leaker",
		"fish": "# fish completion for leaker",
	}
	for shell, first := range firstLines {
		result := runLeakerWith(t, cliOptions{
			args: []string{"completion", shell},
			env:  []string{"LEAKER_PROVIDER_CONFIG=" + config},
		})
		if result.code != 0 || result.stderr != "" {
			t.Fatalf("leaker completion %s exited %d\nstderr:\n%s", shell, result.code, result.stderr)
		}
		if !strings.HasPrefix(result.stdout, first+"\n") {
			t.Errorf("leaker completion %s: output starts with %q, want %q", shell, strings.SplitN(result.stdout, "\n", 2)[0], first)
		}
	}
	if _, err := os.Stat(config); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("printing a completion script created the provider config (stat: %v)", err)
	}
}

// TestCLI_ManPrintsTheManPage: "leaker man" (hidden from --help) prints roff
// for the release packages.
func TestCLI_ManPrintsTheManPage(t *testing.T) {
	result := runLeaker(t, "man")
	if result.code != 0 || result.stderr != "" {
		t.Fatalf("leaker man exited %d\nstderr:\n%s", result.code, result.stderr)
	}
	if !strings.Contains(result.stdout, "\n.TH LEAKER 1 ") || strings.Contains(result.stdout, "Made by") {
		t.Errorf("leaker man printed:\n%s", result.stdout)
	}

	help := runLeaker(t, "--help")
	for line := range strings.SplitSeq(help.stdout, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "man" {
			t.Errorf("--help lists the hidden man command: %q", line)
		}
	}
	if !strings.Contains(help.stdout, "completion") {
		t.Errorf("--help does not list the completion command:\n%s", help.stdout)
	}
}

// TestCLI_BashCompletionLoadsAsDocumented runs the load command the bash
// script's header recommends, on every bash available (macOS /bin/bash 3.2
// ignores "source <(...)").
func TestCLI_BashCompletionLoadsAsDocumented(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash completion runs on Unix")
	}
	script := runLeaker(t, "completion", "bash").stdout
	_, rest, found := strings.Cut(script, "Load it in the current shell with\n#   ")
	load, _, _ := strings.Cut(rest, "\n")
	if !found || load == "" {
		t.Fatalf("the bash script does not document how to load it:\n%s", script)
	}

	var shells []string
	if path, err := exec.LookPath("bash"); err == nil {
		shells = append(shells, path)
	}
	if _, err := os.Stat("/bin/bash"); err == nil && !slices.Contains(shells, "/bin/bash") {
		shells = append(shells, "/bin/bash")
	}
	if len(shells) == 0 {
		t.Skip("bash is not installed")
	}
	for _, bash := range shells {
		cmd := exec.Command(bash, "--norc", "--noprofile", "-c", load+"; complete -p leaker")
		cmd.Env = append(testEnv(t), "PATH="+filepath.Dir(leakerBin(t))+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "_leaker") {
			t.Errorf("%s: %q did not register the completion: %v\n%s", bash, load, err, out)
		}
	}
}
