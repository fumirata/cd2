package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/dynamicpb"
)

// fakeServer answers from a fixed set of paths (true for folders) and canned
// replies, and records every request that would change something.
type fakeServer struct {
	paths   map[string]bool
	replies map[string][]string // JSON by method; the last one repeats
	calls   []string
}

func (f *fakeServer) start(t *testing.T) {
	a := mustAPI(t)
	s := grpc.NewServer(grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
		full, _ := grpc.MethodFromServerStream(stream)
		name := full[strings.LastIndex(full, "/")+1:]
		m := a.method(name)
		req := dynamicpb.NewMessage(m.Input())
		if err := stream.RecvMsg(req); err != nil {
			return err
		}
		reply := `{}`
		if m.Output().Name() == "FileOperationResult" {
			reply = `{"success":true}`
		}
		if r := f.replies[name]; len(r) > 0 {
			if reply = r[0]; len(r) > 1 {
				f.replies[name] = r[1:]
			}
		}
		if name == "FindFileByPath" {
			p := toMap(req)["path"].(string)
			dir, ok := f.paths[p]
			if !ok {
				return status.Error(codes.NotFound, "no such file")
			}
			reply = fmt.Sprintf(`{"isDirectory":%v,"size":7,"writeTime":"2026-01-02T03:04:05.6Z"}`, dir)
		} else if dir, ok := f.paths[fmt.Sprint(toMap(req)["path"])]; name == "GetSubFiles" && ok && !dir {
			return status.Error(codes.InvalidArgument, "can't open a file as directory")
		} else if !strings.HasPrefix(name, "Get") {
			b, _ := protojson.Marshal(req)
			var compact bytes.Buffer
			json.Compact(&compact, b)
			f.calls = append(f.calls, name+" "+compact.String())
		}
		out := dynamicpb.NewMessage(m.Output())
		if err := protojson.Unmarshal([]byte(reply), out); err != nil {
			return err
		}
		return stream.SendMsg(out)
	}))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(l)
	t.Cleanup(s.Stop)
	t.Setenv("CD2_SERVER", l.Addr().String())
	t.Setenv("CD2_TOKEN", "test")
}

func cd2(in string, argv ...string) (string, error) {
	var out bytes.Buffer
	err := run(context.Background(), argv, strings.NewReader(in), &out)
	return out.String(), err
}

func drivePaths() map[string]bool {
	return map[string]bool{"/d": true, "/e": true, "/d/dir": true, "/d/dir/x": false,
		"/d/dir/sub": true, "/d/sub": true, "/d/x": false, "/d/y": false, "/e/dir": true}
}

func TestChanges(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{"mkdir /d/new", `CreateFolder {"parentPath":"/d","folderName":"new"}`},
		{"mkdir -p /d/a/b/ /d/dir", `CreateFolder {"parentPath":"/d/a","folderName":"b"}`},
		{"rm /d/x /d/y", `DeleteFiles {"path":["/d/x","/d/y"]}`},
		{"rm /d/dir -r --permanent", `DeleteFilesPermanently {"path":["/d/dir"]}`},
		{"rm -rf /d/none /d/dir", `DeleteFiles {"path":["/d/dir"]}`},
		{"rm -f /d/none", ``},
		{"mv /d/x /d/new", `RenameFile {"theFilePath":"/d/x","newName":"new"}`},
		{"mv /d/y /d/sub /d/dir -f", `error: /d/dir/sub: already exists`},
		{"mv /d/y /d/dir", `MoveFile {"theFilePaths":["/d/y"],"destPath":"/d/dir","conflictPolicy":"Rename","moveAcrossClouds":true}`},
		{"cp -f /d/x /d/y /d/dir", `CopyFile {"theFilePaths":["/d/x","/d/y"],"destPath":"/d/dir","conflictPolicy":"Overwrite"}`},
		{"cp -r /d/sub /e/dir", `CopyFile {"theFilePaths":["/d/sub"],"destPath":"/e/dir","conflictPolicy":"Rename"}`},
		{"offline a b /d", `AddOfflineFiles {"urls":"a","toFolder":"/d"} AddOfflineFiles {"urls":"b","toFolder":"/d"}`},
		{"lock /d/dir", `LockEncryptedFile {"path":"/d/dir"}`},
		{"unlock --permanent /d/dir", `UnlockEncryptedFile {"path":"/d/dir","password":"p w","permanentUnlock":true}`},
		{"api createfolder parentPath=/d folderName=n", `CreateFolder {"parentPath":"/d","folderName":"n"}`},

		{"token rm a b", `RemoveToken {"value":"a"} RemoveToken {"value":"b"}`},
		{"api ShutdownService -y", `ShutdownService {}`},
		{"api --yes removetoken value=t", `RemoveToken {"value":"t"}`},
		{"api ShutdownService", "usage: --yes"},
		{"api RemoveToken value=t", "usage: --yes"},

		{"mkdir /d/dir", "error: already exists"},
		{"mkdir -p /d/x", "error: already exists"},
		{"mkdir /d/a/b", "error: not found"},
		{"rm /d/dir", "error: use -r"},
		{"rm /d/none", "error: not found"},
		{"rm -rf /d", "error: whole drive"},
		{"rm -rf /d/dir/../..", "error: whole drive"},
		{"rm -rf /", "error: whole drive"},
		{"mv /d /e", "error: whole drive"},
		{"mv /d/x /d/dir", "error: already exists"},
		{"mv /d/x /d/y", "error: not a folder"},
		{"mv /d/x /e/new", "error: no such folder"},
		{"mv -f /d/x /d", "error: itself"},
		{"mv /d/dir /d/dir/sub", "error: into itself"},
		{"cp /d/x /d/new", "error: no such folder"},
		{"cp /d/sub /e", "error: use -r"},
		{"cp -f /d/x /d/dir/x /e", "error: another source"},
		{"put /none /d/x", "error: not a folder"},

		{"mkdir d/new", "usage: full path"},
		{"mkdir /d new", "usage: full path"},
		{"rm", "usage: rm"},
		{"rm -x /d/x", "usage: -x"},
		{"ls /d /e", "usage: ls"},
		{"cp /d/x", "usage: cp"},
		{"api Nope", "usage: --list"},
		{"api CreateFolder nope=1", "usage: nope"},
		{"token", "usage: cd2 token create"},
		{"token nope", "usage: cd2 token rm"},
		{"token rm", "usage: token rm TOKEN"},
		{"token create n allow_nope", "usage: allow_nope"},
		{"nope", "usage: unknown command"},
		{"CreateFolder", "usage: unknown command"},
	} {
		f := &fakeServer{paths: drivePaths()}
		f.start(t)
		out, err := cd2("p w\n", strings.Fields(c.line)...)
		got := strings.Join(f.calls, " ")
		// Protobuf JSON varies its spacing, so compare without it.
		if kind, text, ok := strings.Cut(c.want, ": "); ok && (kind == "error" || kind == "usage") {
			if err == nil || !strings.Contains(err.Error(), text) || isUsage(err) != (kind == "usage") {
				t.Errorf("%s: want %s, got %v", c.line, c.want, err)
			}
			if got != "" {
				t.Errorf("%s: failed, but sent %s", c.line, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s:\n got %s, %v\nwant %s", c.line, got, err, c.want)
		}
		if out != "" && !strings.HasPrefix(c.line, "api") {
			t.Errorf("%s: printed %q", c.line, out)
		}
	}
}

func TestOutput(t *testing.T) {
	listing := []string{`{"subFiles":[
		{"name":"b","fullPathName":"/d/b","isDirectory":true},
		{"name":"a","fullPathName":"/d/a","size":3,"writeTime":"2026-01-02T03:04:05.6Z"}]}`}
	f := &fakeServer{paths: drivePaths(), replies: map[string][]string{
		"GetSubFiles": listing, "GetSearchResults": listing,
		"GetRuntimeInfo":    {`{"productName":"CD","productVersion":"1.2"}`},
		"GetAccountStatus":  {`{"userName":"me","accountPlan":{"planName":"pro"}}`},
		"BackupGetAll":      {`{"backups":[{"backup":{"sourcePath":"/s","destinations":[{"destinationPath":"/d/1"},{"destinationPath":"/d/2"}]}}]}`},
		"ListTokens":        {`{"tokens":[{"friendly_name":"n","rootDir":"/","token":"secret"}]}`},
		"CreateToken":       {`{"token":"new"}`},
		"GetOriginalPath":   {`{"result":"/real/b"}`, `{"result":"/real/a"}`},
		"GetSystemInfo":     {`{"IsLogin":true,"UserName":"me"}`, `{}`},
		"GetAllCloudApis":   {`{"apis":[{"name":"d","userName":"u"},{"name":"x","path":"/e","isLocked":true}]}`},
		"GetMountPoints":    {`{"mountPoints":[{"mountPoint":"X:","sourceDir":"/","isMounted":true}]}`},
		"GetCopyTasks":      {`{"copyTasks":[{"taskMode":"Move","status":"Scanning","sourcePath":"/d/x","totalBytes":9}]}`},
		"GetUploadFileList": {`{"uploadFiles":[{"destPath":"/d/u","size":5,"statusEnum":"Transfer"}]}`},
	}}
	f.start(t)
	for _, c := range []struct{ line, want string }{
		{"ls", "a\nb\n"},
		{"ls -l /d", "file\t3\t2026-01-02T03:04:05Z\ta\ndir\t0\t-\tb\n"},
		{"ls /d/x", "/d/x\n"},
		{"search a", "/real/a\n/real/b\n"},
		{"stat /d/x /d/dir", "file\t7\t2026-01-02T03:04:05Z\t/d/x\ndir\t7\t2026-01-02T03:04:05Z\t/d/dir\n"},
		{"status", "me\n"},
		{"version", "CloudAPIVersion\t-\nosInfo\t-\nproductName\tCD\nproductVersion\t1.2\n"},
		{"backups", "Idle\t/s\t/d/1\t/d/2\n"},
		{"token ls", "n\t/\t-\n"},
		{"token ls -l", "n\t/\t-\tsecret\n"},
		{"token create n", "new\n"},
		{"token create n allow_write allow_list", "new\n"},
		{"drives", "/d\tu\tok\n/e\t-\tlocked\n"},
		{"mounts", "X:\t/\tmounted\n"},
		{"tasks", "move\tScanning\t0\t9\t/d/x\nupload\tTransfer\t0\t5\t/d/u\n"},
	} {
		if out, err := cd2("", strings.Fields(c.line)...); err != nil || out != c.want {
			t.Errorf("%s: got %q, %v", c.line, out, err)
		}
	}
	if n := len(f.calls); n < 2 || strings.Count(f.calls[n-2], "true") != 10 ||
		f.calls[n-1] != `CreateToken {"rootDir":"/","permissions":{"allowList":true,"allowWrite":true},"friendlyName":"n"}` {
		t.Errorf("token create sent %q", f.calls)
	}
	if out, err := cd2("", "acct"); err != nil || !strings.Contains(out, "\naccountPlan.planName\tpro\n") {
		t.Errorf("acct: got %q, %v", out, err)
	}
	if out, err := cd2("", "token", "--help"); err != nil || strings.Count(out, "cd2 token ") != 3 {
		t.Errorf("token --help: got %q, %v", out, err)
	}
	if _, err := cd2("", "status"); err == nil {
		t.Error("status succeeded without a login")
	}
	out, err := cd2(`{"path":"/d"}`, "api", "GetSubFiles", "-")
	if err != nil || strings.Count(out, "\n") != 1 || !json.Valid([]byte(out)) {
		t.Errorf("api -: got %q, %v", out, err)
	}
}

// Every command has help, which needs no server and runs nothing.
func TestHelp(t *testing.T) {
	f := &fakeServer{}
	f.start(t)
	for _, c := range commands {
		if out, err := cd2("", append(strings.Fields(c.name), "--help")...); err != nil || !strings.HasPrefix(out, "usage: cd2 "+c.name) {
			t.Errorf("%s --help: got %q, %v", c.name, out, err)
		}
	}
	out, err := cd2("", "api", "ShutdownService", "--help")
	if err != nil || !strings.HasPrefix(out, "usage: cd2 api [-y] ShutdownService\n") {
		t.Errorf("api METHOD --help: got %q, %v", out, err)
	}
	if out, _ := cd2("", "api", "CreateFolder", "-h"); !strings.HasPrefix(out, "usage: cd2 api CreateFolder parentPath=... folderName=...\n") {
		t.Errorf("api METHOD -h: got %q", out)
	}
	if out, _ := cd2("", "api", "-l", "createfolder"); !strings.HasPrefix(out, "CreateFolder\t") {
		t.Errorf("api -l: got %q", out)
	}
	if len(f.calls) > 0 {
		t.Errorf("help called %v", f.calls)
	}
}

// A copy between drives ends when its task does, and reports its failure.
func TestCopyWaits(t *testing.T) {
	task := func(s string) string {
		return `{"copyTasks":[{"sourcePath":"/d/x","status":"Failed","startTime":"2026-01-01T00:00:00Z"},
			{"sourcePath":"/d/x","startTime":"2026-01-02T00:00:00Z",` + s + `}]}`
	}
	old := `{"copyTasks":[{"sourcePath":"/d/x","status":"Failed","startTime":"2026-01-01T00:00:00Z"}]}`
	for _, c := range []struct {
		last string
		ok   bool
	}{{`"status":"Completed"`, true}, {`"status":"Failed"`, false}, {`"status":"Completed","failedFiles":1`, false}} {
		f := &fakeServer{paths: drivePaths(), replies: map[string][]string{
			"GetCopyTasks": {old, old, task(`"status":"Pending"`), task(c.last)}}}
		f.start(t)
		_, err := cd2("", "cp", "/d/x", "/e")
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v", c.last, err)
		}
		if n := len(f.replies["GetCopyTasks"]); n != 1 {
			t.Errorf("%s: stopped with %d replies left", c.last, n)
		}
	}
}

func TestParse(t *testing.T) {
	opts, args, err := parse("r,recursive f,force permanent", strings.Fields("a -rf - --permanent -- -x --"))
	if err != nil || !opts["recursive"] || !opts["force"] || !opts["permanent"] || opts["help"] ||
		!slices.Equal(args, []string{"a", "-", "-x", "--"}) {
		t.Errorf("got %v %q %v", opts, args, err)
	}
	for _, bad := range []string{"-x", "-rx", "--recurs", "--r", "--force=1"} {
		if _, _, err := parse("r,recursive f,force", []string{bad}); !isUsage(err) {
			t.Errorf("%s: want usage error, got %v", bad, err)
		}
	}
}

// get must leave existing files alone.
func TestGetKeepsFiles(t *testing.T) {
	f := &fakeServer{paths: drivePaths()}
	f.start(t)
	file := filepath.Join(t.TempDir(), "x")
	os.WriteFile(file, []byte("old"), 0o600)
	for _, local := range []string{file, filepath.Dir(file)} {
		if _, err := cd2("", "get", "/d/x", local); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("get to %s: %v", local, err)
		}
	}
	if b, _ := os.ReadFile(file); string(b) != "old" {
		t.Errorf("file is now %q", b)
	}
}
