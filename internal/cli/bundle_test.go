package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportBundleAndImportCommands(t *testing.T) {
	t.Setenv("MEMORS_HOME", t.TempDir())
	t.Setenv("MEMORS_KB", "demo")
	run := func(args ...string) (string, string, int) {
		var out, errOut bytes.Buffer
		code := Main(context.Background(), "dev", args, &out, &errOut)
		return out.String(), errOut.String(), code
	}
	doc := filepath.Join(t.TempDir(), "i.md")
	if err := os.WriteFile(doc, []byte("# gRPC Interceptors\n\nInterceptors run in registration order.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := run("ingest", doc, "--ns", "grpc", "--embed=false"); code != 0 {
		t.Fatalf("ingest: %s %s", out, errOut)
	}
	bundle := filepath.Join(t.TempDir(), "grpc.memors.jsonl.gz")

	// --bundle needs --ns, and a namespace that exists.
	if _, errOut, code := run("export", "--bundle", bundle); code == 0 || !strings.Contains(errOut, "needs --ns") {
		t.Fatalf("export without --ns: %d %s", code, errOut)
	}
	if _, errOut, code := run("export", "--bundle", bundle, "--ns", "nope"); code == 0 || !strings.Contains(errOut, "memors-mcp ls") {
		t.Fatalf("export of a missing namespace: %d %s", code, errOut)
	}
	if _, err := os.Stat(bundle); !os.IsNotExist(err) {
		t.Fatalf("a failed export left a file: %v", err)
	}

	out, errOut, code := run("export", "--bundle", bundle, "--ns", "grpc")
	if code != 0 || !strings.Contains(out, `wrote namespace "grpc"`) || !strings.Contains(out, "1 documents") {
		t.Fatalf("export: %s %s", out, errOut)
	}
	if fi, err := os.Stat(bundle); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("bundle file: %v %v", fi, err)
	}

	// Into another knowledge base, then again: refused with what to do.
	t.Setenv("MEMORS_KB", "other")
	out, errOut, code = run("import", bundle, "--embed=false")
	if code != 0 || !strings.Contains(out, `imported namespace "grpc"`) || !strings.Contains(out, "wait for vectors") {
		t.Fatalf("import: %s %s", out, errOut)
	}
	if out, _, code = run("ls", "--ns", "grpc"); code != 0 || !strings.Contains(out, "gRPC Interceptors") {
		t.Fatalf("ls after import: %s", out)
	}
	if _, errOut, code = run("import", bundle, "--embed=false"); code == 0 || !strings.Contains(errOut, "--as <new-name>") {
		t.Fatalf("second import: %d %s", code, errOut)
	}
	if out, errOut, code = run("import", bundle, "--merge", "--embed=false"); code != 0 || !strings.Contains(out, "already there") {
		t.Fatalf("merge: %s %s", out, errOut)
	}
	if out, errOut, code = run("import", bundle, "--as", "grpc2", "--embed=false"); code != 0 || !strings.Contains(out, "new ids") {
		t.Fatalf("import --as: %s %s", out, errOut)
	}

	// Usage and a file that is not a bundle.
	if _, errOut, code = run("import"); code == 0 || !strings.Contains(errOut, "usage: memors-mcp import") {
		t.Fatalf("import without a file: %d %s", code, errOut)
	}
	if _, errOut, code = run("import", doc, "--embed=false"); code == 0 || !strings.Contains(errOut, "export --bundle") {
		t.Fatalf("import of a markdown file: %d %s", code, errOut)
	}
}
