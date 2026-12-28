package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

func mustAPI(t *testing.T) *API {
	t.Helper()
	a, err := loadAPI()
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func wantJSON(t *testing.T, m proto.Message, want string) {
	t.Helper()
	got := toMap(m)
	var w map[string]any
	d := json.NewDecoder(strings.NewReader(want))
	d.UseNumber()
	if err := d.Decode(&w); err != nil {
		t.Fatal(err)
	}
	for k, v := range w {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func isUsage(err error) bool { u := usageError(""); return errors.As(err, &u) }

// Every command must match the API: method, request fields, flags, columns.
func TestCommandsMatchAPI(t *testing.T) {
	a := mustAPI(t)
	for _, c := range commands {
		m := a.method(c.method)
		if m == nil {
			t.Errorf("%s: no method %s", c.name, c.method)
			continue
		}
		if a.method(c.name) != nil {
			t.Errorf("%s hides an API method", c.name)
		}
		pairs := c.defaults
		for _, f := range strings.Fields(c.fields) {
			pairs = append(pairs, strings.TrimSuffix(f, "+")+"=x")
		}
		if _, err := newRequest(m.Input(), pairs); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		for _, f := range strings.Fields(c.flags) {
			_, field, _ := strings.Cut(f, "=")
			if findField(m.Input(), strings.TrimSuffix(field, ".")) == nil {
				t.Errorf("%s: no request field for %s", c.name, f)
			}
		}
		if c.list == "" {
			continue
		}
		list := m.Output().Fields().ByJSONName(c.list)
		if list == nil || !list.IsList() {
			t.Errorf("%s: no list %s", c.name, c.list)
			continue
		}
		for _, col := range strings.Fields(c.cols) {
			field, _, _ := strings.Cut(col, "?")
			d := list.Message()
			for _, part := range strings.Split(field, ".") {
				var f protoreflect.FieldDescriptor
				if d != nil {
					f = d.Fields().ByJSONName(part)
				}
				if f == nil {
					t.Errorf("%s: no column %s", c.name, col)
					break
				}
				d = f.Message()
			}
		}
	}
}

// Every method can be built, described and encoded.
func TestEveryMethod(t *testing.T) {
	a := mustAPI(t)
	if a.methods().Len() < 200 {
		t.Fatalf("only %d methods", a.methods().Len())
	}
	for i := range a.methods().Len() {
		m := a.methods().Get(i)
		var b strings.Builder
		a.describe(&b, m)
		if !strings.Contains(b.String(), "rpc "+string(m.Name())+"(") {
			t.Errorf("%s: description lacks its definition", m.Name())
		}
		toMap(dynamicpb.NewMessage(m.Input()))
		toMap(dynamicpb.NewMessage(m.Output()))
	}
}

func TestNewRequest(t *testing.T) {
	a := mustAPI(t)
	build := func(method string, pairs ...string) (proto.Message, error) {
		return newRequest(a.method(method).Input(), pairs)
	}
	for _, c := range []struct {
		method string
		pairs  []string
		want   string
	}{
		{"CopyFile", []string{"theFilePaths=/a=b", "thefilepaths=/[c]", "destPath=/d", "conflictPolicy=skip"},
			`{"theFilePaths":["/a=b","/[c]"],"destPath":"/d","conflictPolicy":"Skip"}`},
		{"GetSubFiles", []string{"path=123", "forceRefresh=true"}, `{"path":"123","forceRefresh":true}`},
		{"CreateFolder", []string{"folderName=true"}, `{"folderName":"true"}`},
		{"WriteToFile", []string{"fileHandle=18446744073709551615", "buffer=aGk="},
			`{"fileHandle":"18446744073709551615","buffer":"aGk="}`},
	} {
		if m, err := build(c.method, c.pairs...); err != nil {
			t.Errorf("%s %q: %v", c.method, c.pairs, err)
		} else {
			wantJSON(t, m, c.want)
		}
	}
	m, err := build("CreateToken", "permissions.allow_list=true", "permissions.allow_read=true")
	if err != nil {
		t.Fatal(err)
	}
	p := toMap(m)["permissions"].(map[string]any)
	if p["allowList"] != true || p["allowRead"] != true || p["allowRename"] != false {
		t.Errorf("nested fields: %v", p)
	}
	for _, bad := range []string{"path", "path=", "nope=1", "forceRefresh=maybe", "path.x=1"} {
		if _, err := build("GetSubFiles", bad); !isUsage(err) {
			t.Errorf("%q: want usage error, got %v", bad, err)
		}
	}
	if _, err := build("CopyFile", "conflictPolicy=nope"); !isUsage(err) {
		t.Errorf("bad enum: got %v", err)
	}
}

func TestParse(t *testing.T) {
	isBool := func(f string) bool { return f == "forceRefresh" }
	for _, c := range []struct{ line, want string }{
		{"ls /a --refresh", "forceRefresh=true path=/a"},
		{"cp /a --policy skip /b /d", "conflictPolicy=skip theFilePaths=/a theFilePaths=/b destPath=/d"},
		{"cp /a /d", "theFilePaths=/a destPath=/d conflictPolicy=Rename"},
		{"rm -- --odd", "path=--odd"},
		{"token-create n --perm allow_list", "permissions.allow_list=true friendlyName=n rootDir=/"},
	} {
		f := strings.Fields(c.line)
		got, _, err := findCommand(f[0]).parse(f[1:], isBool)
		if s := strings.Join(got, " "); err != nil || s != c.want {
			t.Errorf("%s: got %q, %v", c.line, s, err)
		}
	}
	for _, bad := range []string{"ls", "ls /a /b", "ls /a --nope", "cp /a", "cp /a /b --policy", "ls /a --json=1"} {
		f := strings.Fields(bad)
		if _, _, err := findCommand(f[0]).parse(f[1:], isBool); !isUsage(err) {
			t.Errorf("%s: want usage error, got %v", bad, err)
		}
	}
}

func TestRow(t *testing.T) {
	c := command{cols: "name isDirectory?dir:file missing b.d.p"}
	item := map[string]any{"name": "x", "isDirectory": true,
		"b": map[string]any{"d": []any{map[string]any{"p": "1"}, map[string]any{"p": "2"}}}}
	if got := c.row(item); got != "x\tdir\t-\t1,2" {
		t.Errorf("got %q", got)
	}
}

func TestFailure(t *testing.T) {
	a := mustAPI(t)
	reply := func(method, js string) error {
		for m, err := range jsonRequests(a.method(method).Output(), strings.NewReader(js)) {
			if err != nil {
				t.Fatal(err)
			}
			return failure(m)
		}
		return nil
	}
	if err := reply("DeleteFiles", `{"success":true}`); err != nil {
		t.Error(err)
	}
	if err := reply("DeleteFiles", `{"errorMessage":"no"}`); err == nil || err.Error() != "no" {
		t.Errorf("got %v", err)
	}
	if err := reply("CreateFolder", `{"result":{"errorMessage":"nested"}}`); err == nil || err.Error() != "nested" {
		t.Errorf("got %v", err)
	}
	if err := reply("GetSystemInfo", `{}`); err != nil {
		t.Error(err)
	}
}

func TestBestToken(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":{"root_dir":"/","permissions":{"x":true}},"b":{"root_dir":"/","permissions":{"x":true,"y":true}}}`:     "b",
		`{"a":{"root_dir":"/sub","permissions":{"x":true,"y":true}},"b":{"root_dir":"/","permissions":{"x":false}}}`: "b",
		`{}`: "", `oops`: "",
	} {
		if got := bestToken([]byte(in)); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}
