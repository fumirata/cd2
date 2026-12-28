package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"

	"github.com/bufbuild/protocompile"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

// The API definition is compiled at startup, so a new CloudDrive2 release only
// needs a new clouddrive.proto.
//
//go:embed clouddrive.proto
var protoSource string

type API struct {
	file protoreflect.FileDescriptor
	conn *grpc.ClientConn
}

func loadAPI() (*API, error) {
	const name = "clouddrive.proto"
	c := protocompile.Compiler{
		Resolver: protocompile.WithStandardImports(&protocompile.SourceResolver{
			Accessor: protocompile.SourceAccessorFromMap(map[string]string{name: protoSource}),
		}),
		SourceInfoMode: protocompile.SourceInfoStandard,
	}
	files, err := c.Compile(context.Background(), name)
	if err != nil {
		return nil, err
	}
	return &API{file: files[0]}, nil
}

func (a *API) methods() protoreflect.MethodDescriptors { return a.file.Services().Get(0).Methods() }

func (a *API) method(name string) protoreflect.MethodDescriptor {
	for i := range a.methods().Len() {
		if m := a.methods().Get(i); strings.EqualFold(string(m.Name()), name) {
			return m
		}
	}
	return nil
}

// call sends the requests and passes each reply to handle. A reply that
// reports failure becomes an error after it has been handled.
func (a *API) call(ctx context.Context, m protoreflect.MethodDescriptor,
	reqs iter.Seq2[proto.Message, error], handle func(proto.Message) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	path := fmt.Sprintf("/%s/%s", m.Parent().FullName(), m.Name())
	s, err := a.conn.NewStream(ctx, &grpc.StreamDesc{
		ClientStreams: m.IsStreamingClient(), ServerStreams: m.IsStreamingServer()}, path)
	if err != nil {
		return err
	}
	for req, err := range reqs {
		if err != nil {
			return err
		}
		if err := s.SendMsg(req); err == io.EOF {
			break // the server ended the call; RecvMsg has the reason
		} else if err != nil {
			return err
		}
	}
	if err := s.CloseSend(); err != nil {
		return err
	}
	for {
		reply := dynamicpb.NewMessage(m.Output())
		if err := s.RecvMsg(reply); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if err := handle(reply); err != nil {
			return err
		}
		if err := failure(reply); err != nil {
			return err
		}
		if !m.IsStreamingServer() {
			return nil
		}
	}
}

// one calls a method with a single request and returns its last reply.
func (a *API) one(ctx context.Context, name string, fields ...string) (map[string]any, error) {
	m := a.method(name)
	req, err := newRequest(m.Input(), fields)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = a.call(ctx, m, single(req), func(r proto.Message) error {
		out = toMap(r)
		return nil
	})
	return out, err
}

func single(m proto.Message) iter.Seq2[proto.Message, error] {
	return func(yield func(proto.Message, error) bool) { yield(m, nil) }
}

// failure reports success=false in a reply or in its "result" field.
func failure(reply proto.Message) error {
	m := reply.ProtoReflect()
	fields := m.Descriptor().Fields()
	if f := fields.ByName("result"); f != nil && f.Message() != nil && !f.IsList() && m.Has(f) {
		return failure(m.Get(f).Message().Interface())
	}
	f := fields.ByName("success")
	if f == nil || f.Kind() != protoreflect.BoolKind || m.Get(f).Bool() {
		return nil
	}
	if f := fields.ByName("errorMessage"); f != nil && m.Get(f).String() != "" {
		return errors.New(m.Get(f).String())
	}
	return errors.New("operation failed")
}

// newRequest builds a message from "field=value" pairs. Fields may be nested
// (a.b=1), and repeating a list field appends to it.
func newRequest(d protoreflect.MessageDescriptor, pairs []string) (proto.Message, error) {
	req := dynamicpb.NewMessage(d)
	for _, p := range pairs {
		path, value, ok := strings.Cut(p, "=")
		if !ok {
			return nil, usageError(fmt.Sprintf("expected field=value, got %q", p))
		}
		// The server reads an empty path as "/", so an unset shell variable
		// could otherwise act on the root.
		if value == "" {
			return nil, usageError("empty value for " + path)
		}
		data, err := fieldJSON(d, path, value)
		if err != nil {
			return nil, err
		}
		part := dynamicpb.NewMessage(d)
		if err := protojson.Unmarshal(data, part); err != nil {
			return nil, usageError(fmt.Sprintf("bad value for %s: %v", path, err))
		}
		proto.Merge(req, part)
	}
	return req, nil
}

// fieldJSON returns the JSON message that sets one field.
func fieldJSON(d protoreflect.MessageDescriptor, path, value string) ([]byte, error) {
	name, rest, nested := strings.Cut(path, ".")
	f := findField(d, name)
	if f == nil {
		return nil, usageError(fmt.Sprintf("%s has no field %q", d.Name(), name))
	}
	var v json.RawMessage
	var err error
	switch {
	case nested && f.Message() != nil && !f.IsList() && !f.IsMap():
		if v, err = fieldJSON(f.Message(), rest, value); err != nil {
			return nil, err
		}
	case nested:
		return nil, usageError(name + " has no nested fields")
	case f.Enum() != nil:
		v = quote(enumName(f.Enum(), value))
	case f.Kind() == protoreflect.StringKind && !f.IsMap(), !json.Valid([]byte(value)):
		v = quote(value)
	default:
		v = json.RawMessage(value)
	}
	if f.IsList() {
		v = json.RawMessage("[" + string(v) + "]")
	}
	return json.Marshal(map[string]json.RawMessage{f.JSONName(): v})
}

func quote(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

func findField(d protoreflect.MessageDescriptor, name string) protoreflect.FieldDescriptor {
	for i := range d.Fields().Len() {
		f := d.Fields().Get(i)
		if strings.EqualFold(string(f.Name()), name) || strings.EqualFold(f.JSONName(), name) {
			return f
		}
	}
	return nil
}

// enumName fixes the case of an enum value. Unknown values are returned
// unchanged and rejected later.
func enumName(e protoreflect.EnumDescriptor, s string) string {
	for i := range e.Values().Len() {
		v := e.Values().Get(i)
		if strings.EqualFold(string(v.Name()), s) || fmt.Sprint(v.Number()) == s {
			return string(v.Name())
		}
	}
	return s
}

// jsonRequests reads any number of JSON messages.
func jsonRequests(d protoreflect.MessageDescriptor, r io.Reader) iter.Seq2[proto.Message, error] {
	return func(yield func(proto.Message, error) bool) {
		for dec := json.NewDecoder(r); ; {
			var raw json.RawMessage
			err := dec.Decode(&raw)
			if err == io.EOF {
				return
			}
			req := dynamicpb.NewMessage(d)
			if err == nil {
				err = protojson.Unmarshal(raw, req)
			}
			if !yield(req, err) || err != nil {
				return
			}
		}
	}
}

func toMap(m proto.Message) map[string]any {
	b, err := protojson.MarshalOptions{EmitDefaultValues: true}.Marshal(m)
	if err != nil {
		panic(err) // replies come from the wire, so they always have a JSON form
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		panic(err)
	}
	return out
}

// listMethods writes a line for each method containing word.
func (a *API) listMethods(w io.Writer, word string) {
	for i := range a.methods().Len() {
		m := a.methods().Get(i)
		if strings.Contains(strings.ToLower(string(m.Name())), strings.ToLower(word)) {
			fmt.Fprintf(w, "%s\t%s\n", m.Name(), strings.TrimSpace(strings.Join(comment(m), "")))
		}
	}
}

// describe writes how to call a method, and the definition of the method and
// every type it uses.
func (a *API) describe(w io.Writer, m protoreflect.MethodDescriptor) {
	yes := ""
	if risky.MatchString(string(m.Name())) {
		yes = "[-y] "
	}
	fmt.Fprintf(w, "usage: cd2 api %s%s", yes, m.Name())
	for i := range m.Input().Fields().Len() {
		fmt.Fprintf(w, " %s=...", m.Input().Fields().Get(i).Name())
	}
	fmt.Fprint(w, "\n\n")
	a.printSource(w, m)
	seen := map[protoreflect.FullName]bool{}
	var visit func(d protoreflect.Descriptor)
	visit = func(d protoreflect.Descriptor) {
		for d.Parent() != d.ParentFile() {
			d = d.Parent()
		}
		if d.ParentFile().Path() != a.file.Path() || seen[d.FullName()] {
			return
		}
		seen[d.FullName()] = true
		fmt.Fprintln(w)
		a.printSource(w, d)
		if md, ok := d.(protoreflect.MessageDescriptor); ok {
			for i := range md.Fields().Len() {
				if f := md.Fields().Get(i); f.Message() != nil && !f.IsMap() {
					visit(f.Message())
				} else if f.Enum() != nil {
					visit(f.Enum())
				}
			}
		}
	}
	visit(m.Input())
	visit(m.Output())
}

func (a *API) printSource(w io.Writer, d protoreflect.Descriptor) {
	for _, l := range comment(d) {
		fmt.Fprintln(w, "//"+l)
	}
	loc := d.ParentFile().SourceLocations().ByDescriptor(d)
	lines := strings.Split(protoSource, "\n")[loc.StartLine : loc.EndLine+1]
	for _, l := range lines {
		fmt.Fprintln(w, strings.TrimRight(l, "\r"))
	}
}

func comment(d protoreflect.Descriptor) []string {
	c := strings.TrimRight(d.ParentFile().SourceLocations().ByDescriptor(d).LeadingComments, "\r\n")
	if c == "" {
		return nil
	}
	return strings.Split(c, "\n")
}
