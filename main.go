// Command cd2 works with CloudDrive2 drives from the command line.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type usageError string

func (e usageError) Error() string { return string(e) }

func usage(w io.Writer) {
	fmt.Fprint(w, "usage: cd2 COMMAND [OPTION]... [ARGUMENT]...\n\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-34s %s\n", c.synopsis(), c.help)
	}
	fmt.Fprint(w, `
  cd2 COMMAND --help                 show the options of a command
  cd2 api METHOD --help              show the fields of an API method
  cd2 --version                      show the version

Paths on a drive are full paths, such as /115open/folder/file.
Commands print nothing when they succeed, unless they have something to show.
Exit status: 0 success, 1 failure, 2 wrong usage.

Environment:
  CD2_SERVER                    [http[s]://]host:port (default 127.0.0.1:19798)
  CD2_TOKEN                     API token
  CD2_USER, CD2_PASS, CD2_TOTP  log in when there is no token
`)
}

func run(ctx context.Context, argv []string, in io.Reader, out io.Writer) error {
	if len(argv) == 0 {
		return usageError("missing command")
	}
	switch argv[0] {
	case "--help", "-h":
		usage(out)
		return nil
	case "--version":
		info, _ := debug.ReadBuildInfo()
		fmt.Fprintln(out, "cd2", info.Main.Version)
		return nil
	}
	var group []string
	for _, c := range commands {
		words := strings.Fields(c.name) // "token ls" is a command of two words
		if len(argv) >= len(words) && slices.Equal(argv[:len(words)], words) {
			if err := c.start(ctx, argv[len(words):], in, out); err != nil {
				return fmt.Errorf("%s: %w", c.name, explain(err))
			}
			return nil
		}
		if words[0] == argv[0] {
			group = append(group, "cd2 "+c.synopsis())
		}
	}
	if group == nil {
		return usageError("unknown command: " + argv[0])
	}
	help := "usage: " + strings.Join(group, "\n       ")
	if len(argv) > 1 && (argv[1] == "--help" || argv[1] == "-h") {
		fmt.Fprintln(out, help)
		return nil
	}
	return usageError(help)
}

func (c *command) start(ctx context.Context, argv []string, in io.Reader, out io.Writer) error {
	opts, args, err := parse(c.opts, argv)
	if err != nil {
		return err
	}
	if opts["help"] && (c.name != "api" || len(args) == 0) {
		c.usage(out)
		return nil
	}
	if len(args) < c.min && !opts["list"] || c.max >= 0 && len(args) > c.max {
		return usageError("usage: cd2 " + c.synopsis())
	}
	api, err := loadAPI()
	if err != nil {
		return err
	}
	if !opts["help"] && !opts["list"] { // these only read the API definition
		if ctx, err = api.connect(ctx); err != nil {
			return err
		}
		defer api.conn.Close()
	}
	return c.run(&call{ctx, api, opts, args, in, out})
}

// parse separates options from arguments. spec lists options as "long" or
// "s,long". Options may be combined (-rf) and may follow arguments; "--" ends
// them.
func parse(spec string, argv []string) (opts map[string]bool, args []string, err error) {
	names := map[string]string{}
	for _, o := range strings.Fields(spec + " h,help") {
		short, long, ok := strings.Cut(o, ",")
		if ok {
			names["-"+short] = long
		} else {
			long = short
		}
		names["--"+long] = long
	}
	opts = map[string]bool{}
	for i, arg := range argv {
		if arg == "--" {
			return opts, append(args, argv[i+1:]...), nil
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			args = append(args, arg)
			continue
		}
		given := []string{arg}
		if !strings.HasPrefix(arg, "--") {
			given = nil
			for _, r := range arg[1:] {
				given = append(given, "-"+string(r))
			}
		}
		for _, g := range given {
			long, ok := names[g]
			if !ok {
				return nil, nil, usageError("unknown option: " + g)
			}
			opts[long] = true
		}
	}
	return opts, args, nil
}

// explain turns a gRPC error into a plain message.
func explain(err error) error {
	s, ok := status.FromError(err)
	if !ok {
		return err
	}
	hint := map[codes.Code]string{
		codes.Unavailable:     "cannot reach CloudDrive2",
		codes.Unauthenticated: "not authorized, check CD2_TOKEN",
	}[s.Code()]
	return fmt.Errorf("%s: %s", cmp.Or(hint, s.Code().String()), s.Message())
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
	fmt.Fprintln(os.Stderr, "cd2:", err)
	if u := usageError(""); errors.As(err, &u) {
		fmt.Fprintln(os.Stderr, "Try 'cd2 --help' or 'cd2 COMMAND --help'.")
		os.Exit(2)
	}
	os.Exit(1)
}
