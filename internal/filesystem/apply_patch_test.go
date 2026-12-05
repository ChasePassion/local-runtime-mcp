package filesystem

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPatchPrevalidationAndEncoding(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	original, err := EncodeCodingText("中文\n旧\n", TextFormat{Encoding: "gb18030", Newline: "\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(a, original, 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(b, []byte("unchanged\n"), 0644); err != nil {
		t.Fatal(err)
	}
	svc := New()
	bad := "*** Begin Patch\n*** Update File: a.txt\n@@\n 中文\n-旧\n+新\n*** Update File: b.txt\n@@\n-absent\n+new\n*** End Patch"
	if _, err = svc.ApplyCodingPatch(context.Background(), dir, bad); err == nil {
		t.Fatal("invalid patch succeeded")
	}
	got, err := os.ReadFile(a)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatal("prevalidation modified first file")
	}
	good := "*** Begin Patch\n*** Update File: a.txt\n@@\n 中文\n-旧\n+新\n*** Add File: nested/new.txt\n+data\n*** Delete File: b.txt\n*** End Patch"
	changes, err := svc.ApplyCodingPatch(context.Background(), dir, good)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 3 {
		t.Fatalf("unexpected changes: %d", len(changes))
	}
	got, err = os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	want, err := EncodeCodingText("中文\n新\n", TextFormat{Encoding: "gb18030", Newline: "\r\n"})
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("encoding or newline was not preserved")
	}
	if _, err = os.Stat(b); !os.IsNotExist(err) {
		t.Fatalf("delete failed: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(dir, "nested", "new.txt"))
	if err != nil || !bytes.Equal(got, []byte("data\n")) {
		t.Fatalf("add failed: %v", err)
	}
}

func TestPatchMoveAndDuplicatePaths(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "old.txt")
	if err := os.WriteFile(src, []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	svc := New()
	patch := "*** Begin Patch\n*** Update File: old.txt\n*** Move to: new.txt\n@@\n-old\n+new\n*** End Patch"
	if _, err := svc.ApplyCodingPatch(context.Background(), dir, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source still present: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "new.txt"))
	if err != nil || !bytes.Equal(b, []byte("new\n")) {
		t.Fatalf("move failed: %v", err)
	}
	duplicate := "*** Begin Patch\n*** Delete File: new.txt\n*** Delete File: new.txt\n*** End Patch"
	if _, err = svc.ApplyCodingPatch(context.Background(), dir, duplicate); err == nil {
		t.Fatal("duplicate paths accepted")
	}
	if _, err = os.Stat(filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestPatchHunksUseOriginalFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "file.txt")
	original := []byte("alpha\ntail\n")
	if err := os.WriteFile(p, original, 0644); err != nil {
		t.Fatal(err)
	}
	svc := New()
	patch := "*** Begin Patch\n*** Update File: file.txt\n@@\n-alpha\n+generated\n@@ generated\n-tail\n+replaced\n*** End Patch"
	if _, err := svc.ApplyCodingPatch(context.Background(), dir, patch); err == nil {
		t.Fatal("accepted hunk anchored only in generated content")
	}
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("file changed after rejection: %v", err)
	}
	valid := "*** Begin Patch\n*** Update File: file.txt\n@@\n-alpha\n+first\n@@\n-tail\n+last\n*** End Patch"
	if _, err = svc.ApplyCodingPatch(context.Background(), dir, valid); err != nil {
		t.Fatal(err)
	}
	got, err = os.ReadFile(p)
	if err != nil || !bytes.Equal(got, []byte("first\nlast\n")) {
		t.Fatalf("valid patch failed: %v", err)
	}
}
