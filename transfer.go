package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const chunkSize = 1 << 20

// link returns a download URL and the headers it needs.
func (a *API) link(ctx context.Context, file string) (string, http.Header, error) {
	r, err := a.one(ctx, "GetDownloadUrlPath", "path="+file)
	if err != nil {
		return "", nil, err
	}
	h := http.Header{}
	if u, _ := r["directUrl"].(string); u != "" {
		if ua, _ := r["userAgent"].(string); ua != "" {
			h.Set("User-Agent", ua)
		}
		extra, _ := r["additionalHeaders"].(map[string]any)
		for k, v := range extra {
			h.Set(k, fmt.Sprint(v))
		}
		return u, h, nil
	}
	p, _ := r["downloadUrlPath"].(string)
	if p == "" {
		return "", nil, errors.New("no download URL for " + file)
	}
	scheme, host := server()
	p = strings.NewReplacer("{SCHEME}", scheme, "{HOST}", host, "{PREVIEW}", "false").Replace(p)
	return scheme + "://" + host + p, h, nil
}

// get downloads a cloud file into a local folder. It never replaces a file.
func (a *API) get(ctx context.Context, file, dir string) (string, error) {
	dest := filepath.Join(dir, path.Base(file))
	if _, err := os.Lstat(dest); err == nil {
		return "", fmt.Errorf("%s already exists", dest)
	}
	url, header, err := a.link(ctx, file)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header = header
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download failed: %s", resp.Status)
	}
	tmp, err := os.CreateTemp(dir, ".cd2-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // does nothing once renamed
	_, err = io.Copy(tmp, resp.Body)
	if err := errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return "", err
	}
	return dest, os.Rename(tmp.Name(), dest)
}

// put uploads a local file into a cloud folder. It never replaces a file.
func (a *API) put(ctx context.Context, file, dir string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", file)
	}
	dest := path.Join(dir, filepath.Base(file))
	if _, err := a.one(ctx, "FindFileByPath", "path="+dest); err == nil {
		return "", fmt.Errorf("%s already exists", dest)
	} else if status.Code(err) != codes.NotFound {
		return "", err
	}
	r, err := a.one(ctx, "CreateFile", "parentPath="+dir, "fileName="+filepath.Base(file))
	if err != nil {
		return "", err
	}
	handle := fmt.Sprint("fileHandle=", r["fileHandle"])

	var pos, written int64
	m := a.method("WriteToFileStream")
	chunks := func(yield func(proto.Message, error) bool) {
		buf := make([]byte, chunkSize)
		for pos < st.Size() {
			n, err := io.ReadFull(f, buf[:min(chunkSize, st.Size()-pos)])
			if err != nil {
				yield(nil, fmt.Errorf("reading %s: %w", file, err))
				return
			}
			req, err := newRequest(m.Input(), []string{handle, fmt.Sprint("startPos=", pos),
				fmt.Sprint("length=", n), "buffer=" + base64.StdEncoding.EncodeToString(buf[:n])})
			pos += int64(n)
			if !yield(req, err) {
				return
			}
		}
	}
	if st.Size() > 0 {
		err = a.call(ctx, m, chunks, func(r proto.Message) error {
			_, err := fmt.Sscan(fmt.Sprint(toMap(r)["bytesWritten"]), &written)
			return err
		})
	}
	_, closeErr := a.one(context.WithoutCancel(ctx), "CloseFile", handle)
	if err == nil && written != st.Size() {
		err = fmt.Errorf("server wrote %d of %d bytes", written, st.Size())
	}
	if err := errors.Join(err, closeErr); err != nil {
		return "", err
	}
	return dest, a.waitUpload(ctx, dest)
}

// waitUpload waits until the server has sent a file to the cloud. Until then
// the file is listed, but the server silently ignores requests to copy it.
func (a *API) waitUpload(ctx context.Context, dest string) error {
	// A finished upload leaves the list. Look twice, in case it is not there yet.
	for absent := 0; absent < 2; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		r, err := a.one(ctx, "GetUploadFileList", "getAll=true")
		if err != nil {
			return err
		}
		absent++
		uploads, _ := r["uploadFiles"].([]any)
		for _, u := range uploads {
			if lookup(u, "destPath") != dest {
				continue
			}
			absent = 0
			switch state := lookup(u, "statusEnum"); state {
			case "Finish":
				return nil
			case "Cancelled", "Skipped", "Ignored", "Error", "FatalError":
				return fmt.Errorf("upload of %s: %v %v", dest, state, lookup(u, "errorMessage"))
			}
		}
	}
	return nil
}
