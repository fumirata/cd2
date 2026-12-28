// Command cd2 is a command line client for the whole CloudDrive2 gRPC API.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type usageError string

func (e usageError) Error() string { return string(e) }

func usage(w io.Writer) {
	fmt.Fprint(w, "cd2 - CloudDrive2 command line client\n\nCommands (--json prints the full reply):\n")
	line := func(synopsis, help string) { fmt.Fprintf(w, "  %-42s %s\n", synopsis, help) }
	for _, c := range commands {
		line(c.name+" "+c.args, c.help)
	}
	line("get FILE [LOCALDIR]", "download a file")
	line("put LOCALFILE DIR", "upload a file and wait until it is stored")
	line("url FILE", "print a download URL")
	line("--version", "show the version of cd2 itself")
	fmt.Fprint(w, `
Any API method:
  api [WORD]                                 list methods, or those containing WORD
  api METHOD                                 show a method and its fields
  METHOD [field=value]...                    call it; a.b=value sets a nested field
  METHOD -                                   call it with JSON from standard input

Environment:
  CD2_SERVER                    [http[s]://]host:port (default 127.0.0.1:19798)
  CD2_TOKEN                     API token
  CD2_USER, CD2_PASS, CD2_TOTP  log in when there is no token
`)
}

func run(ctx context.Context, argv []string, in io.Reader, out io.Writer) error {
	if len(argv) == 0 || argv[0] == "help" || argv[0] == "-h" || argv[0] == "--help" {
		usage(out)
		return nil
	}
	if argv[0] == "--version" {
		info, _ := debug.ReadBuildInfo()
		fmt.Fprintln(out, "cd2", info.Main.Version)
		return nil
	}
	api, err := loadAPI()
	if err != nil {
		return err
	}
	name, args := argv[0], argv[1:]
	if name == "api" {
		return api.list(out, strings.Join(args, " "))
	}

	// Build the request before connecting, so mistakes show up at once.
	var action func(context.Context) error
	if c := findCommand(name); c != nil {
		action, err = api.command(c, args, out)
	} else if m := api.method(name); m != nil {
		action, err = api.raw(m, args, in, out)
	} else {
		action, err = api.transfer(name, args, out)
	}
	if err != nil {
		return err
	}
	if ctx, err = api.connect(ctx); err != nil {
		return err
	}
	defer api.conn.Close()
	return action(ctx)
}

// list prints one method in full, or a line for each method containing word.
func (a *API) list(w io.Writer, word string) error {
	if m := a.method(word); m != nil {
		a.describe(w, m)
		return nil
	}
	found := false
	for i := range a.methods().Len() {
		m := a.methods().Get(i)
		if strings.Contains(strings.ToLower(string(m.Name())), strings.ToLower(word)) {
			found = true
			fmt.Fprintf(w, "%-36s%s\n", m.Name(), strings.Join(comment(m), ""))
		}
	}
	if !found {
		return usageError("no method contains " + word)
	}
	return nil
}

func (a *API) command(c *command, args []string, out io.Writer) (func(context.Context) error, error) {
	m := a.method(c.method)
	pairs, asJSON, err := c.parse(args, func(field string) bool {
		f := findField(m.Input(), field)
		return f != nil && f.Kind() == protoreflect.BoolKind
	})
	if err != nil {
		return nil, err
	}
	req, err := newRequest(m.Input(), pairs)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		items := []any{}
		err := a.call(ctx, m, single(req), func(r proto.Message) error {
			if c.list == "" {
				return printJSON(out, toMap(r), "  ")
			}
			more, _ := toMap(r)[c.list].([]any)
			items = append(items, more...)
			return nil
		})
		if err != nil || c.list == "" {
			return err
		}
		if asJSON {
			return printJSON(out, items, "  ")
		}
		for _, item := range items {
			fmt.Fprintln(out, c.row(item))
		}
		return nil
	}, nil
}

// raw calls any method. Streamed replies are printed one per line as they come.
func (a *API) raw(m protoreflect.MethodDescriptor, args []string, in io.Reader, out io.Writer) (func(context.Context) error, error) {
	var reqs iter.Seq2[proto.Message, error]
	if len(args) == 1 && args[0] == "-" {
		reqs = jsonRequests(m.Input(), in)
	} else {
		req, err := newRequest(m.Input(), args)
		if err != nil {
			return nil, err
		}
		reqs = single(req)
	}
	indent := "  "
	if m.IsStreamingServer() {
		indent = ""
	}
	return func(ctx context.Context) error {
		return a.call(ctx, m, reqs, func(r proto.Message) error { return printJSON(out, toMap(r), indent) })
	}, nil
}

func (a *API) transfer(name string, args []string, out io.Writer) (func(context.Context) error, error) {
	var f func(ctx context.Context) (string, error)
	switch {
	case name == "url" && len(args) == 1:
		f = func(ctx context.Context) (string, error) { u, _, err := a.link(ctx, args[0]); return u, err }
	case name == "get" && (len(args) == 1 || len(args) == 2):
		f = func(ctx context.Context) (string, error) { return a.get(ctx, args[0], append(args, ".")[1]) }
	case name == "put" && len(args) == 2:
		f = func(ctx context.Context) (string, error) { return a.put(ctx, args[0], args[1]) }
	case name == "url" || name == "get" || name == "put":
		return nil, usageError("wrong number of arguments for " + name)
	default:
		return nil, usageError("unknown command or method: " + name)
	}
	for _, s := range args {
		if s == "" {
			return nil, usageError("empty argument")
		}
	}
	return func(ctx context.Context) error {
		s, err := f(ctx)
		if err == nil {
			fmt.Fprintln(out, s)
		}
		return err
	}, nil
}

func printJSON(w io.Writer, v any, indent string) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	return e.Encode(v)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		os.Exit(130)
	}
	if u := usageError(""); errors.As(err, &u) {
		fmt.Fprintf(os.Stderr, "ERROR: %s\nRun 'cd2 help' for usage.\n", u)
		os.Exit(2)
	}
	if s, ok := status.FromError(err); ok {
		hint := map[codes.Code]string{
			codes.Unavailable:     "cannot reach CloudDrive2",
			codes.Unauthenticated: "not authorized, check CD2_TOKEN",
		}[s.Code()]
		err = fmt.Errorf("%s: %s", cmp.Or(hint, s.Code().String()), s.Message())
	}
	fmt.Fprintln(os.Stderr, "ERROR:", err)
	os.Exit(1)
}
