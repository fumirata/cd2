package main

import (
	"fmt"
	"slices"
	"strings"
)

// A command is a short name for one API method.
type command struct {
	name, args, help string
	method           string
	fields           string   // request fields for the arguments; "+" takes one or more
	flags            string   // "flag=field"; a field ending in "." takes a list of names to turn on
	defaults         []string // "field=value", unless a flag sets the same field
	list             string   // reply field to print as a table; empty prints JSON
	cols             string   // table columns; "field?a:b" prints a or b
}

const fileCols = " size isDirectory?dir:file"

var commands = []command{
	{name: "ls", args: "PATH [--refresh]", help: "list a folder",
		method: "GetSubFiles", fields: "path", flags: "refresh=forceRefresh", list: "subFiles", cols: "name" + fileCols},
	{name: "find", args: "PATH NAME [--refresh] [--content]", help: "search by name, or also by content",
		method: "GetSearchResults", fields: "path searchFor", flags: "refresh=forceRefresh content=contentSearch",
		defaults: []string{"fuzzyMatch=true"}, list: "subFiles", cols: "fullPathName" + fileCols},
	{name: "info", args: "PATH", help: "show file details", method: "FindFileByPath", fields: "path"},
	{name: "mkdir", args: "PARENT NAME", help: "create a folder and any missing parents",
		method: "CreateFolder", fields: "parentPath folderName"},
	{name: "mv", args: "SRC... DEST [--policy P]", help: "move; P is overwrite, rename (default) or skip",
		method: "MoveFile", fields: "theFilePaths+ destPath", flags: "policy=conflictPolicy",
		defaults: []string{"conflictPolicy=Rename"}},
	{name: "cp", args: "SRC... DEST [--policy P]", help: "copy",
		method: "CopyFile", fields: "theFilePaths+ destPath", flags: "policy=conflictPolicy",
		defaults: []string{"conflictPolicy=Rename"}},
	{name: "rn", args: "PATH NEWNAME", help: "rename", method: "RenameFile", fields: "theFilePath newName"},
	{name: "rm", args: "PATH...", help: "delete", method: "DeleteFiles", fields: "path+"},
	{name: "rmperm", args: "PATH...", help: "delete permanently", method: "DeleteFilesPermanently", fields: "path+"},
	{name: "lock", args: "PATH", help: "lock an encrypted file", method: "LockEncryptedFile", fields: "path"},
	{name: "unlock", args: "PATH PASSWORD [--permanent]", help: "unlock an encrypted file",
		method: "UnlockEncryptedFile", fields: "path password", flags: "permanent=permanentUnlock"},
	{name: "offline", args: "URL DIR", help: "add an offline download",
		method: "AddOfflineFiles", fields: "urls toFolder"},

	{name: "clouds", help: "list cloud drives", method: "GetAllCloudApis",
		list: "apis", cols: "name userName isLocked?locked:ok readOnly?RO:RW path"},
	{name: "mounts", help: "list mount points", method: "GetMountPoints",
		list: "mountPoints", cols: "mountPoint name sourceDir isMounted?mounted:unmounted"},
	{name: "copy-tasks", help: "list copy and move tasks", method: "GetCopyTasks",
		list: "copyTasks", cols: "status sourcePath destPath uploadedBytes totalBytes"},
	{name: "dl-tasks", help: "list downloads", method: "GetDownloadFileList",
		list: "downloadFiles", cols: "filePath fileLength bytesPerSecond"},
	{name: "ul-tasks", help: "list uploads", method: "GetUploadFileList", defaults: []string{"getAll=true"},
		list: "uploadFiles", cols: "destPath status transferedBytes size"},
	{name: "backups", help: "list backups", method: "BackupGetAll",
		list: "backups", cols: "status backup.sourcePath backup.destinations.destinationPath"},
	{name: "settings", help: "show system settings", method: "GetSystemSettings"},
	{name: "acct", help: "show the account", method: "GetAccountStatus"},
	{name: "stat", help: "show the login state", method: "GetSystemInfo"},
	{name: "version", help: "show the server version", method: "GetRuntimeInfo"},

	{name: "tokens", help: "list API tokens", method: "ListTokens",
		list: "tokens", cols: "friendlyName rootDir expiresIn"},
	{name: "token-create", args: "NAME [--perm allow_xxx]...", help: "create an API token, read-only by default",
		method: "CreateToken", fields: "friendlyName", flags: "perm=permissions.",
		defaults: []string{"rootDir=/", "permissions.allow_list=true", "permissions.allow_search=true",
			"permissions.allow_read=true", "permissions.allow_get_mounts=true",
			"permissions.allow_get_transfer_tasks=true", "permissions.allow_get_cloud_apis=true",
			"permissions.allow_get_system_settings=true", "permissions.allow_get_backups=true",
			"permissions.allow_get_account_info=true", "permissions.allow_view_runtime_info=true"}},
	{name: "token-rm", args: "TOKEN", help: "revoke an API token", method: "RemoveToken", fields: "value"},
}

func findCommand(name string) *command {
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == name })
	if i < 0 {
		return nil
	}
	return &commands[i]
}

// parse turns command line arguments into "field=value" pairs. isBool tells
// whether a field is a switch, which takes no value.
func (c *command) parse(argv []string, isBool func(field string) bool) (pairs []string, asJSON bool, err error) {
	flags := map[string]string{}
	for _, f := range strings.Fields(c.flags) {
		k, v, _ := strings.Cut(f, "=")
		flags[k] = v
	}
	var pos []string
	set := map[string]bool{}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			pos = append(pos, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			pos = append(pos, arg)
			continue
		}
		name, value, hasValue := strings.Cut(arg[2:], "=")
		field, ok := flags[name]
		switch {
		case name == "json" && !hasValue:
			asJSON = true
			continue
		case !ok:
			return nil, false, usageError("unknown option: " + arg)
		case isBool(field) && !hasValue:
			value = "true"
		case !hasValue:
			if i++; i == len(argv) {
				return nil, false, usageError(arg + " needs a value")
			}
			value = argv[i]
		}
		if strings.HasSuffix(field, ".") {
			field, value = field+value, "true"
		}
		pairs = append(pairs, field+"="+value)
		set[topField(field)] = true
	}

	fields := strings.Fields(c.fields)
	extra := len(pos) - len(fields)
	if extra < 0 || extra > 0 && !strings.Contains(c.fields, "+") {
		return nil, false, usageError(strings.TrimSpace("usage: cd2 " + c.name + " " + c.args))
	}
	for _, f := range fields {
		n := 1
		if name, many := strings.CutSuffix(f, "+"); many {
			f, n = name, 1+extra
		}
		for _, v := range pos[:n] {
			pairs = append(pairs, f+"="+v)
		}
		pos = pos[n:]
	}
	for _, d := range c.defaults {
		if !set[topField(d)] {
			pairs = append(pairs, d)
		}
	}
	return pairs, asJSON, nil
}

func topField(s string) string { return s[:strings.IndexAny(s+".", ".=")] }

// row formats one table line.
func (c *command) row(item any) string {
	var out []string
	for _, col := range strings.Fields(c.cols) {
		field, choice, isChoice := strings.Cut(col, "?")
		s := text(lookup(item, field))
		if isChoice {
			yes, no, _ := strings.Cut(choice, ":")
			if s = no; lookup(item, field) == true {
				s = yes
			}
		}
		out = append(out, s)
	}
	return strings.Join(out, "\t")
}

// lookup follows a dotted path, going into every element of a list.
func lookup(v any, path string) any {
	if path == "" {
		return v
	}
	if l, ok := v.([]any); ok {
		out := make([]any, len(l))
		for i, x := range l {
			out[i] = lookup(x, path)
		}
		return out
	}
	name, rest, _ := strings.Cut(path, ".")
	m, _ := v.(map[string]any)
	return lookup(m[name], rest)
}

func text(v any) string {
	switch v := v.(type) {
	case nil:
		return "-"
	case []any:
		out := make([]string, len(v))
		for i, x := range v {
			out[i] = text(x)
		}
		return strings.Join(out, ",")
	}
	return fmt.Sprint(v)
}
