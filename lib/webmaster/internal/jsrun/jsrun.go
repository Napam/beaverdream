// Package jsrun runs JavaScript from Go tests in node or bun.
package jsrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run runs harness against the script block inside src, passing the script
// path and scenario as arguments, and returns what it printed. It uses node
// or bun, whichever is installed, and skips the test when neither is.
func Run(t *testing.T, src, harness, scenario string) []byte {
	t.Helper()

	start := strings.Index(src, "<script>")
	end := strings.LastIndex(src, "</script>")
	if start < 0 || end < start {
		t.Fatal("the script has no script block")
	}
	scriptPath := writeFile(t, "script.js", src[start+len("<script>"):end])
	harnessPath := writeFile(t, "harness.js", harness)
	return run(t, harnessPath, scriptPath, scenario)
}

// RunModule runs harness against the module at modulePath, passing the file's
// absolute path and scenario as arguments, and returns what it printed. The
// harness runs as an ES module and loads the file with
// import(pathToFileURL(...).href). RunModule skips the test when neither node
// nor bun is installed.
func RunModule(t *testing.T, modulePath, harness, scenario string) []byte {
	t.Helper()

	path, err := filepath.Abs(modulePath)
	if err != nil {
		t.Fatalf("resolve module path %s: %v", modulePath, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("module %s: %v", modulePath, err)
	}
	harnessPath := writeFile(t, "harness.mjs", harness)
	return run(t, harnessPath, path, scenario)
}

// run starts the installed runtime with the harness and its two arguments.
func run(t *testing.T, harnessPath, sourcePath, scenario string) []byte {
	t.Helper()

	bin, err := runtime()
	if err != nil {
		t.Skip("neither node nor bun is installed")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, harnessPath, sourcePath, scenario).
		CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", filepath.Base(bin), err, out)
	}
	return out
}

// writeFile puts one harness input in the test's temporary directory.
func writeFile(t *testing.T, name, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func runtime() (string, error) {
	var lastErr error
	for _, name := range []string{"node", "bun"} {
		path, err := exec.LookPath(name)
		if err == nil {
			return path, nil
		}
		lastErr = err
	}
	return "", lastErr
}
