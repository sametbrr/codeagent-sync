package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sametbrr/codeagent-sync/internal/platform"
	"github.com/spf13/cobra"
)

type upstream struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}
type gatewayHeaders map[string]string

func (h gatewayHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	for k, v := range h {
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}
func transport(s map[string]any) (mcp.Transport, error) {
	b, e := json.Marshal(s)
	if e != nil {
		return nil, e
	}
	var u upstream
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&u) != nil || (u.URL == "") == (u.Command == "") {
		return nil, errors.New("invalid gateway transport")
	}
	if u.URL != "" {
		if len(u.Env)+len(u.Args) > 0 {
			return nil, errors.New("unexpected process settings")
		}
		return &mcp.StreamableClientTransport{Endpoint: u.URL, DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: gatewayHeaders(u.Headers), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
	}
	if len(u.Headers) > 0 {
		return nil, errors.New("unexpected HTTP headers")
	}
	cmd := exec.Command(u.Command, u.Args...)
	cmd.Env = os.Environ()
	for k, v := range u.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return &mcp.CommandTransport{Command: cmd}, nil
}

type query struct {
	Server    string         `json:"server"`
	Tool      string         `json:"tool,omitempty"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

func gateway(load func() (servers, error)) *mcp.Server {
	id := &mcp.Implementation{Name: "codeagent-gateway", Version: "1"}
	s := mcp.NewServer(id, nil)

	mcp.AddTool(s, &mcp.Tool{Name: "servers", Description: "List configured server names without starting them."}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		ss, err := load()
		if err != nil {
			return nil, nil, err
		}
		names := make([]string, 0, len(ss))
		for n := range ss {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, names, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "dispatch", Description: "Set server to discover its tools. Supply tool and arguments to invoke one. Each request opens a fresh session."}, func(ctx context.Context, _ *mcp.CallToolRequest, q query) (*mcp.CallToolResult, any, error) {
		ss, err := load()
		if err != nil {
			return nil, nil, err
		}
		spec, ok := ss[q.Server]
		if !ok {
			return nil, nil, errors.New("unknown server")
		}
		t, e := transport(spec)
		if e != nil {
			return nil, nil, e
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		c, e := mcp.NewClient(id, nil).Connect(ctx, t, nil)
		if e != nil {
			return nil, nil, errors.New("cannot connect to configured server")
		}
		defer func() { _ = c.Close() }()
		if q.Tool == "" {
			var tools []*mcp.Tool
			for tool, e := range c.Tools(ctx, nil) {
				if e != nil {
					return nil, nil, errors.New("tool discovery failed")
				}
				tools = append(tools, tool)
			}
			return nil, tools, nil
		}
		if q.Arguments == nil {
			q.Arguments = map[string]any{}
		}
		r, e := c.CallTool(ctx, &mcp.CallToolParams{Name: q.Tool, Arguments: q.Arguments})
		if e != nil {
			return nil, nil, errors.New("upstream call failed")
		}
		return r, nil, nil
	})
	return s
}
func (a *app) gatewayCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "gateway", Short: "Serve the local MCP catalog over stdio on demand", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		d, e := platform.LocalDirs()
		if e != nil {
			return e
		}
		hub := agents(d)["hub"]
		return gateway(func() (servers, error) { _, ss, e := hub.read(); return ss, e }).Run(cmd.Context(), &mcp.StdioTransport{})
	}}
	cmd.AddCommand(&cobra.Command{Use: "remove NAME", Short: "Remove a server from the local gateway", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		d, e := platform.LocalDirs()
		if e != nil {
			return e
		}
		eng := newEngine(d, nil, nil)
		return eng.WithLock(func() error {
			hub := agents(d)["hub"]
			_, ss, e := hub.read()
			if e != nil {
				return e
			}
			if _, ok := ss[args[0]]; !ok {
				return errors.New("unknown server")
			}
			delete(ss, args[0])
			b, e := json.MarshalIndent(map[string]servers{"mcpServers": ss}, "", "  ")
			if e != nil {
				return e
			}
			backup, e := eng.StartBackup("gateway remove")
			if e != nil {
				return e
			}
			defer func() { _ = backup.Close() }()
			path := platform.LinkTarget(hub.file)
			if e := backup.Save(path); e != nil {
				return e
			}
			return platform.WriteFileAtomic(path, b, 0600)
		})
	}})
	return cmd
}
