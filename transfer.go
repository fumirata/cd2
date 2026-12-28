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
	"slices"
	"strings"
	"time"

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

func printURL(c *call) error {
	p, err := fullPaths(c.args[0])
	if err != nil {
		return err
	}
	u, _, err := c.link(c.ctx, p[0])
	if err == nil {
		fmt.Fprintln(c.out, u)
	}
	return err
}

func cat(c *call) error {
	ps, err := fullPaths(c.args...)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if err := c.download(c.ctx, p, c.out); err != nil {
			return err
		}
	}
	return nil
}

func get(c *call) error {
	p, err := fullPaths(c.args[0])
	if err != nil {
		return err
	}
	dest := append(c.args, ".")[1]
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		name := path.Base(p[0])
		if !filepath.IsLocal(name) || filepath.Base(name) != name {
			return fmt.Errorf("%s: give a local file name, this one is not valid here", p[0])
		}
		dest = filepath.Join(dest, name)
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("%s: already exists", dest)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".cd2-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // does nothing once renamed
	err = c.download(c.ctx, p[0], tmp)
	if err := errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

func (a *API) download(ctx context.Context, file string, w io.Writer) error {
	url, header, err := a.link(ctx, file)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header = header
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: download failed: %s", file, resp.Status)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

func put(c *call) error {
	files := c.args[:len(c.args)-1]
	dir, err := fullPaths(c.args[len(files)])
	if err != nil {
		return err
	}
	d, err := c.stat(c.ctx, dir[0])
	if err != nil {
		return err
	}
	if !isDir(d) {
		return fmt.Errorf("%s: not a folder", dir[0])
	}
	for _, f := range files {
		if err := c.upload(c.ctx, f, dir[0]); err != nil {
			return err
		}
	}
	return nil
}

func (a *API) upload(ctx context.Context, file, dir string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", file)
	}
	dest := path.Join(dir, filepath.Base(file))
	if err := a.absent(ctx, dest); err != nil {
		return err
	}
	r, err := a.one(ctx, "CreateFile", "parentPath="+dir, "fileName="+filepath.Base(file))
	if err != nil {
		return err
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
		return err
	}
	return a.waitUpload(ctx, dest)
}

// waitUpload waits until the server has sent a file to the cloud. Until then
// the file is listed, but the server silently ignores requests to copy it.
func (a *API) waitUpload(ctx context.Context, dest string) error {
	// A finished upload leaves the list. Look again, in case it is not there yet.
	return poll(ctx, 3, func() (bool, error) {
		r, err := a.one(ctx, "GetUploadFileList", "getAll=true")
		if err != nil {
			return false, err
		}
		for _, u := range list(r, "uploadFiles") {
			if u["destPath"] != dest {
				continue
			}
			switch u["statusEnum"] {
			case "Finish":
				return false, nil
			case "Cancelled", "Skipped", "Ignored", "Error", "FatalError":
				return false, fmt.Errorf("%s: upload failed: %v %v", dest, u["statusEnum"], u["errorMessage"])
			}
			return true, nil
		}
		return false, nil
	})
}

// finishCopy runs a copy or move and waits for the tasks it starts. Between
// drives, the server only starts a task and replies at once.
func (a *API) finishCopy(ctx context.Context, srcs []string, dest string, start func() error) error {
	tasks := func() ([]map[string]any, error) {
		r, err := a.one(ctx, "GetCopyTasks")
		return list(r, "copyTasks"), err
	}
	id := func(t map[string]any) string {
		return fmt.Sprint(t["sourcePath"], "\n", t["destPath"], "\n", t["startTime"])
	}
	earlier := map[string]bool{}
	before, err := tasks()
	if err != nil {
		return err
	}
	for _, t := range before {
		earlier[id(t)] = true
	}
	if err := start(); err != nil {
		return err
	}
	looks := 1
	for _, s := range srcs {
		if drive(s) != drive(dest) {
			looks = 3 // a task must follow, but may take a moment to appear
		}
	}
	return poll(ctx, looks, func() (bool, error) {
		now, err := tasks()
		if err != nil {
			return false, err
		}
		busy := false
		for _, t := range now {
			if earlier[id(t)] || !slices.Contains(srcs, fmt.Sprint(t["sourcePath"])) {
				continue
			}
			for _, n := range []string{"failedFiles", "failedFolders", "cancelledFiles"} {
				if t["status"] == "Failed" || t["status"] == "Completed" && fmt.Sprint(t[n]) != "0" {
					return false, fmt.Errorf("%v: transfer failed, see: cd2 api GetCopyTasks", t["sourcePath"])
				}
			}
			busy = busy || t["status"] != "Completed"
		}
		return busy, nil
	})
}

func drive(p string) string { return strings.Split(p, "/")[1] }

// poll calls busy every second until it has been false for a number of looks
// in a row.
func poll(ctx context.Context, looks int, busy func() (bool, error)) error {
	for idle := 0; ; {
		b, err := busy()
		if err != nil {
			return err
		}
		if idle++; b {
			idle = 0
		}
		if idle == looks {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
