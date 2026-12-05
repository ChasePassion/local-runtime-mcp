package filesystem

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCodingTextRoundTripAndStaleGuard(t *testing.T) {
	for _, encoding := range []string{"utf8", "utf8-bom", "utf16le", "gb18030"} {
		t.Run(encoding, func(t *testing.T) {
			format := TextFormat{Encoding: encoding, Newline: "\r\n"}
			original, err := EncodeCodingText("中文\n第二行\n", format)
			if err != nil {
				t.Fatal(err)
			}
			text, detected, err := DecodeCodingText(original)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := EncodeCodingText(text, detected)
			if err != nil || !bytes.Equal(encoded, original) {
				t.Fatalf("round trip failed: %v", err)
			}
			p := filepath.Join(t.TempDir(), "file.txt")
			if err = os.WriteFile(p, original, 0644); err != nil {
				t.Fatal(err)
			}
			svc := New()
			if err = svc.CommitCodingText(context.Background(), p, []byte("stale"), []byte("replacement")); err == nil {
				t.Fatal("stale commit succeeded")
			}
			got, err := os.ReadFile(p)
			if err != nil || !bytes.Equal(got, original) {
				t.Fatalf("file changed: %v", err)
			}
		})
	}
}

func TestCodingTextRejectsInvalidUTF16(t *testing.T) {
	for _, input := range [][]byte{{0xff, 0xfe, 0x41}, {0xff, 0xfe, 0x00, 0xd8}} {
		if _, _, err := DecodeCodingText(input); err == nil {
			t.Fatal("invalid UTF-16 was accepted")
		}
	}
}
