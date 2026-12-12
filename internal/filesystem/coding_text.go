package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"golang.org/x/crypto/blake2b"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// TextFormat describes the byte representation of a logical Unicode file.
type TextFormat struct{ Encoding, Newline string }

func DecodeCodingText(data []byte) (string, TextFormat, error) {
	f := TextFormat{Encoding: "utf8", Newline: "\n"}
	var decoded []byte
	var err error
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		f.Encoding = "utf16le"
		decoded, _, err = transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.ExpectBOM).NewDecoder(), data)
		if err == nil {
			var round []byte
			round, _, err = transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder(), decoded)
			if err == nil && !bytes.Equal(round, data) {
				err = errors.New("unsupported or invalid text encoding")
			}
		}
	case bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}):
		f.Encoding = "utf8-bom"
		decoded = data[3:]
	case utf8.Valid(data):
		decoded = data
	default:
		f.Encoding = "gb18030"
		decoded, _, err = transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), data)
		if err == nil {
			var round []byte
			round, _, err = transform.Bytes(simplifiedchinese.GB18030.NewEncoder(), decoded)
			if err == nil && !bytes.Equal(round, data) {
				err = errors.New("unsupported or invalid text encoding")
			}
		}
	}
	if err != nil || !utf8.Valid(decoded) || bytes.IndexByte(decoded, 0) >= 0 {
		return "", f, errors.New("unsupported or invalid text encoding")
	}
	if bytes.Contains(decoded, []byte("\r\n")) {
		f.Newline = "\r\n"
	}
	return strings.ReplaceAll(string(decoded), "\r\n", "\n"), f, nil
}

func EncodeCodingText(text string, f TextFormat) ([]byte, error) {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, errors.New("content must be valid text")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if f.Newline == "\r\n" {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	switch f.Encoding {
	case "", "utf8":
		return []byte(text), nil
	case "utf8-bom":
		return append([]byte{0xef, 0xbb, 0xbf}, []byte(text)...), nil
	case "utf16le":
		b, _, e := transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder(), []byte(text))
		return b, e
	case "gb18030":
		b, _, e := transform.Bytes(simplifiedchinese.GB18030.NewEncoder(), []byte(text))
		if e != nil {
			return nil, e
		}
		d, _, e := transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), b)
		if e != nil || string(d) != text {
			return nil, errors.New("text cannot be encoded without loss")
		}
		return b, nil
	default:
		return nil, fmt.Errorf("unsupported encoding %q", f.Encoding)
	}
}

// CommitCodingText compares the original bytes while holding the same path lock
// used by the existing filesystem service, then commits with its atomic writer.
// A nil expected value requires that the target does not exist.
func (s *Service) CommitCodingText(ctx context.Context, path string, expected, updated []byte) error {
	if expected == nil {
		return s.CommitCodingTextHash(ctx, path, nil, updated)
	}
	h := blake2b.Sum256(expected)
	return s.CommitCodingTextHash(ctx, path, &h, updated)
}

var ErrStale = errors.New("file has been modified since read")

func (s *Service) CommitCodingTextHash(ctx context.Context, path string, expected *[32]byte, updated []byte) error {
	resolved, err := resolve(path)
	if err != nil {
		return err
	}
	unlock, err := s.acquire(ctx, resolved)
	if err != nil {
		return err
	}
	defer unlock()
	info, err := os.Lstat(resolved)
	mode := os.FileMode(0644)
	if errors.Is(err, os.ErrNotExist) {
		if expected != nil {
			return ErrStale
		}
		if err = ensureParent(resolved, true); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		if expected == nil {
			return errors.New("file already exists")
		}
		if !info.Mode().IsRegular() {
			return errors.New("write path must be a regular file")
		}
		current, e := os.ReadFile(resolved)
		if e != nil {
			return e
		}
		if blake2b.Sum256(current) != *expected {
			return ErrStale
		}
		mode = info.Mode().Perm()
	}
	return atomicWrite(ctx, resolved, updated, mode, expected == nil)
}
