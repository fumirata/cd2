package main

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

// tokenFile is where a local CloudDrive2 service keeps its API tokens.
const tokenFile = "/opt/clouddrive2/config/api_tokens.json"

func server() (scheme, host string) {
	s := cmp.Or(os.Getenv("CD2_SERVER"), "127.0.0.1:19798")
	scheme, host, ok := strings.Cut(s, "://")
	if !ok {
		scheme, host = "http", s
	}
	return scheme, strings.TrimRight(host, "/")
}

// connect opens the connection and returns a context that carries the token.
// Without a token only the public methods work.
func (a *API) connect(ctx context.Context) (context.Context, error) {
	scheme, host := server()
	creds := insecure.NewCredentials()
	if scheme == "https" {
		creds = credentials.NewTLS(nil)
	}
	conn, err := grpc.NewClient(host, grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20)))
	if err != nil {
		return ctx, err
	}
	a.conn = conn

	token := os.Getenv("CD2_TOKEN")
	if token == "" {
		if data, err := os.ReadFile(tokenFile); err == nil {
			token = bestToken(data)
		}
	}
	if pass := os.Getenv("CD2_PASS"); token == "" && pass != "" {
		fields := []string{"userName=" + os.Getenv("CD2_USER"), "password=" + pass}
		if t := os.Getenv("CD2_TOTP"); t != "" {
			fields = append(fields, "totpCode="+t)
		}
		r, err := a.one(ctx, "GetToken", fields...)
		if err != nil {
			return ctx, err
		}
		token, _ = r["token"].(string)
	}
	if token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	}
	return ctx, nil
}

// bestToken picks a token for "/" if there is one, then the one with the most
// permissions.
func bestToken(data []byte) string {
	var tokens map[string]struct {
		RootDir     string          `json:"root_dir"`
		Permissions map[string]bool `json:"permissions"`
	}
	if json.Unmarshal(data, &tokens) != nil {
		return ""
	}
	best, top := "", -1
	for token, t := range tokens {
		score := 0
		if t.RootDir == "/" {
			score = 1000
		}
		for _, on := range t.Permissions {
			if on {
				score++
			}
		}
		if score > top || score == top && token < best {
			best, top = token, score
		}
	}
	return best
}
