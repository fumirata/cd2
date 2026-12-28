package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type command struct {
	name, args string
	min, max   int    // number of arguments; max -1 means any
	opts       string // see parse
	help       string
	details    string
	run        func(*call) error
}

// call is one use of a command.
type call struct {
	ctx context.Context
	*API
	opts map[string]bool
	args []string
	in   io.Reader
	out  io.Writer
}

var commands = []command{
	{"ls", "[-l] [PATH]", 0, 1, "l,long refresh", "list a folder",
		"  -l, --long   show type, size, time and name\n  --refresh    ask the drive again instead of using the cache\n", ls},
	{"search", "[-l] WORD [PATH]", 1, 2, "l,long content", "find files by name",
		"  -l, --long   show type, size, time and path\n  --content    also search inside files, where the drive supports it\n", search},
	{"stat", "PATH...", 1, -1, "", "show type, size, time and path", "", stat},
	{"cat", "FILE...", 1, -1, "", "write files to standard output", "", cat},
	{"get", "FILE [LOCAL]", 1, 2, "", "download a file",
		"LOCAL is a folder or a new file name. An existing file is never replaced.\n", get},
	{"put", "LOCAL... FOLDER", 2, -1, "", "upload files",
		"Waits until the drive has the files. An existing file is never replaced.\n", put},
	{"mkdir", "[-p] PATH...", 1, -1, "p,parents", "create folders",
		"  -p, --parents   create missing parents; accept existing folders\n", mkdir},
	{"cp", "[-rf] SOURCE... FOLDER", 2, -1, "r,recursive f,force", "copy into a folder",
		"  -r, --recursive   copy folders too\n  -f, --force       replace existing files\n", cp},
	{"mv", "[-f] SOURCE... DEST", 2, -1, "f,force", "move into a folder, or rename",
		"  -f, --force   replace existing files\n\nDEST is an existing folder, or a new name in the same folder.\n", mv},
	{"rm", "[-rf] PATH...", 1, -1, "r,recursive f,force permanent", "delete to the recycle bin",
		"  -r, --recursive   delete folders too\n  -f, --force       ignore missing files\n  --permanent       bypass the recycle bin, where the drive supports it\n", rm},
	{"url", "FILE", 1, 1, "", "print a download address", "", printURL},
	{"offline", "URL... FOLDER", 2, -1, "", "let the drive download links", "", offline},
	{"lock", "PATH", 1, 1, "", "lock an encrypted folder", "", lock},
	{"unlock", "PATH", 1, 1, "permanent", "unlock an encrypted folder",
		"  --permanent   stay unlocked after a restart\n\nReads the password from standard input.\n", unlock},
	{"drives", "", 0, 0, "", "show path, user and state of drives", "", drives},
	{"mounts", "", 0, 0, "", "show mount point, source and state", "", mounts},
	{"tasks", "", 0, 0, "", "show kind, state, bytes done, total and path of transfers", "", tasks},
	{"status", "", 0, 0, "", "show the user; fail if not logged in", "", loginStatus},
	{"acct", "", 0, 0, "", "show the account", "", show("GetAccountStatus")},
	{"settings", "", 0, 0, "", "show system settings", "", show("GetSystemSettings")},
	{"version", "", 0, 0, "", "show the version of CloudDrive2", "", show("GetRuntimeInfo")},
	{"backups", "", 0, 0, "", "show state, source and destinations of backups", "", backups},
	{"token ls", "[-l]", 0, 0, "l,long", "show name, folder and seconds left of API tokens",
		"  -l, --long   also show the tokens themselves, which are secret\n", tokenLs},
	{"token create", "NAME [PERMISSION]...", 1, -1, "", "create an API token and print it",
		"The token is read-only, unless permissions such as allow_list are given.\nTo see them all: cd2 api CreateToken --help\n", tokenCreate},
	{"token rm", "TOKEN...", 1, -1, "", "revoke API tokens", "", tokenRm},
	{"api", "[-y] METHOD [FIELD=VALUE]... | -", 1, -1, "l,list y,yes", "call any API method",
		`  -l, --list [WORD]   list methods, or those containing WORD
  METHOD --help       show the fields of a method
  -y, --yes           do not ask before methods that are hard to undo

a.b=VALUE sets a nested field; repeat a field to add to a list.
"-" reads the request as JSON from standard input. The reply is JSON.

  cd2 api CreateFolder parentPath=/115open folderName=new
`, callAPI},
}

func (c *command) synopsis() string { return strings.TrimSpace(c.name + " " + c.args) }

func (c *command) usage(w io.Writer) {
	fmt.Fprintf(w, "usage: cd2 %s\n\n%s\n", c.synopsis(), c.help)
	if c.details != "" {
		fmt.Fprintf(w, "\n%s", c.details)
	}
}

// fullPaths checks and cleans paths on a drive.
func fullPaths(ps ...string) ([]string, error) {
	out := make([]string, len(ps))
	for i, p := range ps {
		if !path.IsAbs(p) {
			return nil, usageError(fmt.Sprintf("need a full path like /drive/folder, not %q", p))
		}
		out[i] = path.Clean(p)
	}
	return out, nil
}

// noDrives refuses to move or delete a whole drive.
func noDrives(ps []string) error {
	for _, p := range ps {
		if path.Dir(p) == "/" {
			return fmt.Errorf("%s: refusing to act on a whole drive", p)
		}
	}
	return nil
}

var errNotFound = errors.New("not found")

func (a *API) stat(ctx context.Context, p string) (map[string]any, error) {
	if p == "/" {
		return map[string]any{"fullPathName": "/", "isDirectory": true}, nil
	}
	f, err := a.one(ctx, "FindFileByPath", "path="+p)
	if status.Code(err) == codes.NotFound {
		return nil, fmt.Errorf("%s: %w", p, errNotFound)
	}
	return f, err
}

// absent fails if a path exists.
func (a *API) absent(ctx context.Context, p string) error {
	_, err := a.stat(ctx, p)
	if err == nil {
		return fmt.Errorf("%s: already exists", p)
	}
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

func isDir(f map[string]any) bool { return f["isDirectory"] == true }

func long(f map[string]any, name string) string {
	kind := "file"
	if isDir(f) {
		kind = "dir"
	}
	when := "-"
	if t, err := time.Parse(time.RFC3339, fmt.Sprint(f["writeTime"])); err == nil {
		when = t.UTC().Format(time.RFC3339)
	}
	return row(kind, f["size"], when, name)
}

func row(cols ...any) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		if out[i] = "-"; c != nil && c != "" {
			out[i] = fmt.Sprint(c)
		}
	}
	return strings.Join(out, "\t")
}

// files prints the files of a streamed listing, sorted by name.
func (c *call) files(method string, name func(map[string]any) (string, error), fields ...string) error {
	m := c.method(method)
	req, err := newRequest(m.Input(), fields)
	if err != nil {
		return err
	}
	var found []map[string]any
	err = c.call(c.ctx, m, single(req), func(r proto.Message) error {
		found = append(found, list(toMap(r), "subFiles")...)
		return nil
	})
	if err != nil {
		return err
	}
	for _, f := range found {
		if f["name"], err = name(f); err != nil {
			return err
		}
	}
	slices.SortFunc(found, func(a, b map[string]any) int {
		return strings.Compare(a["name"].(string), b["name"].(string))
	})
	for _, f := range found {
		c.print(f, f["name"].(string))
	}
	return nil
}

func (c *call) print(f map[string]any, name string) {
	if c.opts["long"] {
		name = long(f, name)
	}
	fmt.Fprintln(c.out, name)
}

func list(m map[string]any, field string) []map[string]any {
	var out []map[string]any
	items, _ := m[field].([]any)
	for _, x := range items {
		if x, ok := x.(map[string]any); ok {
			out = append(out, x)
		}
	}
	return out
}

func ls(c *call) error {
	p, err := fullPaths(append(c.args, "/")[0])
	if err != nil {
		return err
	}
	name := func(f map[string]any) (string, error) { return fmt.Sprint(f["name"]), nil }
	err = c.files("GetSubFiles", name, "path="+p[0], fmt.Sprint("forceRefresh=", c.opts["refresh"]))
	if status.Code(err) == codes.InvalidArgument { // the path is a file
		f, err := c.stat(c.ctx, p[0])
		if err == nil {
			c.print(f, p[0])
		}
		return err
	}
	return err
}

func search(c *call) error {
	p, err := fullPaths(append(c.args, "/")[1])
	if err != nil {
		return err
	}
	// Results have a virtual path, on which rm reports success but does nothing.
	realPath := func(f map[string]any) (string, error) {
		r, err := c.one(c.ctx, "GetOriginalPath", fmt.Sprint("path=", f["fullPathName"]))
		return fmt.Sprint(r["result"]), err
	}
	return c.files("GetSearchResults", realPath, "path="+p[0], "searchFor="+c.args[0],
		"fuzzyMatch=true", fmt.Sprint("contentSearch=", c.opts["content"]))
}

func stat(c *call) error {
	ps, err := fullPaths(c.args...)
	if err != nil {
		return err
	}
	for _, p := range ps {
		f, err := c.stat(c.ctx, p)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, long(f, p))
	}
	return nil
}

func mkdir(c *call) error {
	ps, err := fullPaths(c.args...)
	if err != nil {
		return err
	}
	for _, p := range ps {
		f, err := c.stat(c.ctx, p)
		if err == nil && c.opts["parents"] && isDir(f) {
			continue
		}
		if err == nil {
			return fmt.Errorf("%s: already exists", p)
		}
		if !errors.Is(err, errNotFound) {
			return err
		}
		if !c.opts["parents"] {
			if _, err := c.stat(c.ctx, path.Dir(p)); err != nil {
				return err
			}
		}
		// The server creates missing parents by itself.
		if _, err := c.one(c.ctx, "CreateFolder", "parentPath="+path.Dir(p), "folderName="+path.Base(p)); err != nil {
			return err
		}
	}
	return nil
}

func cp(c *call) error { return c.transfer("CopyFile") }

func mv(c *call) error { return c.transfer("MoveFile") }

// transfer copies or moves files. All checks come first, so that a mistake
// changes nothing.
func (c *call) transfer(method string) error {
	ps, err := fullPaths(c.args...)
	if err != nil {
		return err
	}
	srcs, dest := ps[:len(ps)-1], ps[len(ps)-1]
	move := method == "MoveFile"
	if err := noDrives(srcs); err != nil {
		return err
	}
	for _, s := range srcs {
		f, err := c.stat(c.ctx, s)
		if err != nil {
			return err
		}
		if isDir(f) && !move && !c.opts["recursive"] {
			return fmt.Errorf("%s: is a folder, use -r", s)
		}
		if strings.HasPrefix(dest+"/", s+"/") {
			return fmt.Errorf("%s: cannot go into itself", s)
		}
	}

	d, err := c.stat(c.ctx, dest)
	if errors.Is(err, errNotFound) && move && len(srcs) == 1 && path.Dir(srcs[0]) == path.Dir(dest) {
		_, err := c.one(c.ctx, "RenameFile", "theFilePath="+srcs[0], "newName="+path.Base(dest))
		return err
	}
	if errors.Is(err, errNotFound) {
		return fmt.Errorf("%s: no such folder", dest)
	}
	if err != nil {
		return err
	}
	if !isDir(d) {
		return fmt.Errorf("%s: not a folder", dest)
	}

	policy := "Rename" // cannot lose data if a file appears after the check
	if c.opts["force"] {
		policy = "Overwrite"
	}
	fields := []string{"destPath=" + dest, "conflictPolicy=" + policy}
	targets := map[string]bool{}
	for _, s := range srcs {
		target := path.Join(dest, path.Base(s))
		if target == s || targets[target] {
			return fmt.Errorf("%s: would replace itself or another source", s)
		}
		targets[target] = true
		old, err := c.stat(c.ctx, target)
		switch {
		case errors.Is(err, errNotFound):
		case err != nil:
			return err
		case isDir(old) || !c.opts["force"]:
			return fmt.Errorf("%s: already exists", target)
		}
		fields = append(fields, "theFilePaths="+s)
	}
	if move {
		fields = append(fields, "moveAcrossClouds=true")
	}
	return c.finishCopy(c.ctx, srcs, dest, func() error {
		_, err := c.one(c.ctx, method, fields...)
		return err
	})
}

func rm(c *call) error {
	ps, err := fullPaths(c.args...)
	if err != nil {
		return err
	}
	if err := noDrives(ps); err != nil {
		return err
	}
	var fields []string
	for _, p := range ps {
		f, err := c.stat(c.ctx, p)
		if errors.Is(err, errNotFound) && c.opts["force"] {
			continue
		}
		if err != nil {
			return err
		}
		if isDir(f) && !c.opts["recursive"] {
			return fmt.Errorf("%s: is a folder, use -r", p)
		}
		fields = append(fields, "path="+p)
	}
	if fields == nil {
		return nil
	}
	method := "DeleteFiles"
	if c.opts["permanent"] {
		method = "DeleteFilesPermanently"
	}
	_, err = c.one(c.ctx, method, fields...)
	return err
}

func offline(c *call) error {
	urls := c.args[:len(c.args)-1]
	dir, err := fullPaths(c.args[len(urls)])
	if err != nil {
		return err
	}
	for _, u := range urls {
		if _, err := c.one(c.ctx, "AddOfflineFiles", "urls="+u, "toFolder="+dir[0]); err != nil {
			return fmt.Errorf("%s: %w", u, explain(err))
		}
	}
	return nil
}

func lock(c *call) error {
	p, err := fullPaths(c.args[0])
	if err != nil {
		return err
	}
	_, err = c.one(c.ctx, "LockEncryptedFile", "path="+p[0])
	return err
}

func unlock(c *call) error {
	p, err := fullPaths(c.args[0])
	if err != nil {
		return err
	}
	password, err := readPassword(c.in)
	if err != nil {
		return err
	}
	_, err = c.one(c.ctx, "UnlockEncryptedFile", "path="+p[0], "password="+password,
		fmt.Sprint("permanentUnlock=", c.opts["permanent"]))
	return err
}

// readPassword reads one line, without showing it on a terminal.
func readPassword(in io.Reader) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(os.Stderr, "Password: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	s, err := bufio.NewReader(in).ReadString('\n')
	if err == io.EOF {
		err = nil
	}
	return strings.TrimRight(s, "\r\n"), err
}

func choose(cond any, yes, no string) string {
	if cond == true {
		return yes
	}
	return no
}

func drives(c *call) error {
	r, err := c.one(c.ctx, "GetAllCloudApis")
	for _, d := range list(r, "apis") {
		state := choose(d["isLocked"], "locked", choose(d["readOnly"], "read-only", "ok"))
		p := d["path"]
		if p == nil || p == "" {
			p = "/" + fmt.Sprint(d["name"])
		}
		fmt.Fprintln(c.out, row(p, d["userName"], state))
	}
	return err
}

func mounts(c *call) error {
	r, err := c.one(c.ctx, "GetMountPoints")
	for _, m := range list(r, "mountPoints") {
		fmt.Fprintln(c.out, row(m["mountPoint"], m["sourceDir"], choose(m["isMounted"], "mounted", "unmounted")))
	}
	return err
}

func tasks(c *call) error {
	copies, err := c.one(c.ctx, "GetCopyTasks")
	if err != nil {
		return err
	}
	uploads, err := c.one(c.ctx, "GetUploadFileList", "getAll=true")
	if err != nil {
		return err
	}
	downloads, err := c.one(c.ctx, "GetDownloadFileList")
	if err != nil {
		return err
	}
	for _, t := range list(copies, "copyTasks") {
		kind := strings.ToLower(fmt.Sprint(t["taskMode"]))
		fmt.Fprintln(c.out, row(kind, t["status"], t["uploadedBytes"], t["totalBytes"], t["sourcePath"]))
	}
	for _, t := range list(uploads, "uploadFiles") {
		fmt.Fprintln(c.out, row("upload", t["statusEnum"], t["transferedBytes"], t["size"], t["destPath"]))
	}
	for _, t := range list(downloads, "downloadFiles") {
		fmt.Fprintln(c.out, row("download", "Transfer", nil, t["fileLength"], t["filePath"]))
	}
	return nil
}

func loginStatus(c *call) error {
	r, err := c.one(c.ctx, "GetSystemInfo")
	if err != nil {
		return err
	}
	if r["IsLogin"] != true {
		return errors.New("not logged in")
	}
	fmt.Fprintln(c.out, r["UserName"])
	return nil
}

// show returns a command that prints a reply as one "field value" line each.
// Nested fields are written a.b, as in requests.
func show(method string) func(*call) error {
	return func(c *call) error {
		r, err := c.one(c.ctx, method)
		if err == nil {
			c.printFields("", r)
		}
		return err
	}
}

func (c *call) printFields(name string, v any) {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			c.printFields(strings.TrimPrefix(name+"."+k, "."), v[k])
		}
	case []any:
		for _, x := range v {
			c.printFields(name, x)
		}
	default:
		fmt.Fprintln(c.out, row(name, v))
	}
}

func backups(c *call) error {
	r, err := c.one(c.ctx, "BackupGetAll")
	for _, b := range list(r, "backups") {
		backup, _ := b["backup"].(map[string]any)
		cols := []any{b["status"], backup["sourcePath"]}
		for _, d := range list(backup, "destinations") {
			cols = append(cols, d["destinationPath"])
		}
		fmt.Fprintln(c.out, row(cols...))
	}
	return err
}

func tokenLs(c *call) error {
	r, err := c.one(c.ctx, "ListTokens")
	for _, t := range list(r, "tokens") {
		cols := []any{t["friendlyName"], t["rootDir"], t["expiresIn"]}
		if c.opts["long"] {
			cols = append(cols, t["token"])
		}
		fmt.Fprintln(c.out, row(cols...))
	}
	return err
}

func tokenCreate(c *call) error {
	permissions := c.args[1:]
	if len(permissions) == 0 {
		permissions = []string{"allow_list", "allow_search", "allow_read", "allow_get_mounts",
			"allow_get_transfer_tasks", "allow_get_cloud_apis", "allow_get_system_settings",
			"allow_get_backups", "allow_get_account_info", "allow_view_runtime_info"}
	}
	fields := []string{"friendlyName=" + c.args[0], "rootDir=/"}
	for _, p := range permissions {
		fields = append(fields, "permissions."+p+"=true")
	}
	r, err := c.one(c.ctx, "CreateToken", fields...)
	if err == nil {
		fmt.Fprintln(c.out, r["token"])
	}
	return err
}

func tokenRm(c *call) error {
	for _, t := range c.args {
		if _, err := c.one(c.ctx, "RemoveToken", "value="+t); err != nil {
			return err
		}
	}
	return nil
}

// risky matches methods that delete, stop or cannot easily be undone.
var risky = regexp.MustCompile(`^(Delete|Remove|BackupRemove|Clear|Purge|Cancel|Unmount|Logout|Unbind|Revoke|Kickout|` +
	`ShutdownService|RestartService|UpdateSystem|ResetAccount|Change|Disable|Regenerate|TransferBalance|JoinPlan|ActivatePlan)`)

// confirm asks on a terminal. Scripts must pass --yes.
func confirm(in io.Reader, what string) error {
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return usageError(what + " is hard to undo; add --yes to run it")
	}
	fmt.Fprintf(os.Stderr, "Run %s? [y/N] ", what)
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
		return errors.New("cancelled")
	}
	return nil
}

func callAPI(c *call) error {
	if c.opts["list"] {
		c.listMethods(c.out, strings.Join(c.args, " "))
		return nil
	}
	m := c.method(c.args[0])
	if m == nil {
		return usageError(fmt.Sprintf("no method %s; search with: cd2 api --list WORD", c.args[0]))
	}
	if c.opts["help"] {
		c.describe(c.out, m)
		return nil
	}
	var reqs iter.Seq2[proto.Message, error]
	if fields := c.args[1:]; len(fields) == 1 && fields[0] == "-" {
		reqs = jsonRequests(m.Input(), c.in)
	} else {
		req, err := newRequest(m.Input(), fields)
		if err != nil {
			return err
		}
		reqs = single(req)
	}
	if risky.MatchString(string(m.Name())) && !c.opts["yes"] {
		if err := confirm(c.in, string(m.Name())); err != nil {
			return err
		}
	}
	e := json.NewEncoder(c.out)
	e.SetEscapeHTML(false)
	if !m.IsStreamingServer() { // streamed replies are printed one per line
		e.SetIndent("", "  ")
	}
	return c.call(c.ctx, m, reqs, func(r proto.Message) error { return e.Encode(toMap(r)) })
}
