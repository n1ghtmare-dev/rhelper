package ops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// decodeArgs unmarshals raw into v; missing args decode as the zero value.
func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("bad args: %w", err)
	}
	return nil
}

// fileRead returns one chunk of a file (see proto.FileReadArgs).
func fileRead(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.FileReadArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Path == "" {
		return nil, errors.New("path is required")
	}
	if a.Offset < 0 || a.Length < 0 {
		return nil, errors.New("offset and length must not be negative")
	}
	n := a.Length
	if n == 0 || n > proto.FileChunkSize {
		n = proto.FileChunkSize
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", a.Path)
	}
	if st.Size() > proto.FileReadMaxBytes {
		return nil, fmt.Errorf("file too big: %d bytes (limit %d)", st.Size(), proto.FileReadMaxBytes)
	}
	if a.Offset > st.Size() {
		return nil, fmt.Errorf("offset %d is past the end of the file (%d bytes)", a.Offset, st.Size())
	}
	buf := make([]byte, n)
	k, err := f.ReadAt(buf, a.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	// The file may change between calls: EOF is what this read saw.
	eof := errors.Is(err, io.EOF) || a.Offset+int64(k) >= st.Size()
	return proto.FileReadResult{
		DataB64: base64.StdEncoding.EncodeToString(buf[:k]),
		Offset:  a.Offset,
		Size:    st.Size(),
		EOF:     eof,
	}, nil
}

// uploadPrefix names the temp files of chunked uploads (next to the target).
const uploadPrefix = ".rh-upload-"

// uploadTemp resolves the temp file of an upload in progress; name must be
// one this agent handed out (a bare ".rh-upload-*" file name).
func uploadTemp(dir, name string) (string, error) {
	if !strings.HasPrefix(name, uploadPrefix) || name != filepath.Base(name) || strings.ContainsAny(name, `/\:`) {
		return "", fmt.Errorf("bad upload %q", name)
	}
	return filepath.Join(dir, name), nil
}

// fileWrite stores one chunk of an upload (see proto.FileWriteArgs).
func fileWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.FileWriteArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Path == "" {
		return nil, errors.New("path is required")
	}
	dir := filepath.Dir(a.Path)
	if a.Abort {
		tmp, err := uploadTemp(dir, a.Upload)
		if err != nil {
			return nil, err
		}
		if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return proto.FileWriteResult{}, nil
	}
	data, err := base64.StdEncoding.DecodeString(a.DataB64)
	if err != nil {
		return nil, fmt.Errorf("bad data_b64: %w", err)
	}
	if len(data) > proto.FileChunkSize {
		return nil, fmt.Errorf("chunk too big: %d bytes (limit %d)", len(data), proto.FileChunkSize)
	}
	if a.Offset < 0 {
		return nil, errors.New("offset must not be negative")
	}

	var f *os.File
	if a.Offset == 0 && a.Truncate {
		if a.Mkdirs {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, err
			}
		}
		if st, err := os.Stat(a.Path); err == nil && st.IsDir() {
			return nil, fmt.Errorf("%s is a directory", a.Path)
		}
		if f, err = os.CreateTemp(dir, uploadPrefix+"*"); err != nil {
			return nil, err
		}
	} else {
		if a.Truncate {
			return nil, errors.New("truncate is only allowed at offset 0")
		}
		tmp, err := uploadTemp(dir, a.Upload)
		if err != nil {
			return nil, err
		}
		if f, err = os.OpenFile(tmp, os.O_WRONLY, 0); err != nil {
			return nil, fmt.Errorf("upload %s: %w (start the upload over)", a.Upload, err)
		}
	}
	// Any failure drops the whole upload: the target is never touched and no
	// temp file is left behind.
	ok, closed := false, false
	defer func() {
		if !closed {
			f.Close()
		}
		if !ok {
			os.Remove(f.Name())
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() != a.Offset {
		return nil, fmt.Errorf("chunk at offset %d, but %d bytes were received so far (start the upload over)", a.Offset, st.Size())
	}
	if _, err := f.WriteAt(data, a.Offset); err != nil {
		return nil, err
	}
	size := a.Offset + int64(len(data))
	if !a.Final {
		closed = true
		if err := f.Close(); err != nil {
			return nil, err
		}
		ok = true
		return proto.FileWriteResult{Size: size, Upload: filepath.Base(f.Name())}, nil
	}
	// CreateTemp makes 0600 files; the result should look like any written file.
	if err := f.Chmod(0o644); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	closed = true
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(f.Name(), a.Path); err != nil {
		return nil, err
	}
	ok = true
	return proto.FileWriteResult{Size: size}, nil
}
