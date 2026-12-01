package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// fakeServe records that the serve path ran instead of binding ports.
type fakeServe struct {
	called bool
	err    error
}

func (f *fakeServe) serve(ctx context.Context, _ func(string) (string, bool), stdout io.Writer) error {
	f.called = ctx != nil && stdout != nil
	return f.err
}

// execute runs the command tree on args with env as the environment, and
// returns what it wrote to stdout.
func execute(t *testing.T, args []string, env map[string]string, serve serveFunc) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root := newRootCmd(lookupFrom(env), serve)
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(io.Discard)
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestServePath(t *testing.T) {
	for _, args := range [][]string{nil, {"serve"}} {
		t.Run(strings.Join(append([]string{"radar"}, args...), "_"), func(t *testing.T) {
			f := &fakeServe{}
			if _, err := execute(t, args, nil, f.serve); err != nil || !f.called {
				t.Errorf("err = %v, served = %v; want nil, true", err, f.called)
			}
		})
	}
	t.Run("failure_exits_1", func(t *testing.T) {
		f := &fakeServe{err: errors.New("listen failed")}
		_, err := execute(t, nil, nil, f.serve)
		if got := exitCode(err); got != exitFailure {
			t.Errorf("exitCode(%v) = %d, want %d", err, got, exitFailure)
		}
	})
}

func TestUsageErrorsExit2(t *testing.T) {
	for _, args := range [][]string{
		{"bogus"},
		{"--bogus"},
		{"serve", "extra"},
		{"version", "--bogus"},
		{"version", "extra"},
		{"healthcheck", "extra"},
		{"perf", "bogus"},
		{"perf", "fetch", "extra"},
		{"perf", "measure", "extra"},
		{"perf", "turnover", "extra"},
		{"perf", "compare", "extra"},
		{"frames", "extra"},
		{"perf", "measure", "--runs", "0"},
		{"perf", "turnover", "--minutes", "0"},
		{"frames", "--site", "NOPE"},
		{"frames", "--frames", "0"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			f := &fakeServe{}
			_, err := execute(t, args, nil, f.serve)
			if got := exitCode(err); got != exitUsage || f.called {
				t.Errorf("exitCode(%v) = %d, served = %v; want %d, false", err, got, f.called, exitUsage)
			}
		})
	}
}

func TestVersionCommand(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"version"}, "development\n"},
		{[]string{"version", "--json"}, `{"version":"development","commit":"","date":""}` + "\n"},
	}
	for _, tc := range tests {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			got, err := execute(t, tc.args, nil, (&fakeServe{}).serve)
			if err != nil || got != tc.want {
				t.Errorf("out = %q, err = %v; want %q, nil", got, err, tc.want)
			}
		})
	}
}

// section returns the lines of help text under heading, up to the next blank
// line.
func section(help, heading string) string {
	_, after, ok := strings.Cut(help, heading+"\n")
	if !ok {
		return ""
	}
	body, _, _ := strings.Cut(after, "\n\n")
	return body
}

func TestHelpGroups(t *testing.T) {
	help, err := execute(t, []string{"--help"}, nil, (&fakeServe{}).serve)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string][]string{
		"Service:":         {"serve", "healthcheck", "version"},
		"Developer tools:": {"perf", "frames"},
	}
	for heading, cmds := range groups {
		body := section(help, heading)
		for _, c := range cmds {
			if !strings.Contains(body, "  "+c+" ") {
				t.Errorf("%s section %q does not list %s", heading, body, c)
			}
		}
	}

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"perf"}, []string{"measure", "fetch", "turnover", "compare"}},
		{[]string{"perf", "--help"}, []string{"measure", "fetch", "turnover", "compare"}},
		{[]string{"frames", "--help"}, []string{"--site", "--frames", "--from", "--out"}},
	} {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			got, err := execute(t, tc.args, nil, (&fakeServe{}).serve)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("help does not mention %s:\n%s", w, got)
				}
			}
		})
	}
}

// Every command that needs the configuration reads it through the injected
// lookup and the same loader as serve, so a bad value fails each one with
// serve's own validation error.
func TestCommandsLoadConfigLikeServe(t *testing.T) {
	bad := map[string]string{"PORT": "0x10"}
	_, serveErr := execute(t, nil, bad, serveCommand)
	if serveErr == nil {
		t.Fatal("serve accepted PORT=0x10")
	}
	for _, args := range [][]string{
		{"perf", "fetch"},
		{"perf", "measure"},
		{"perf", "turnover"},
		{"frames"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			_, err := execute(t, args, bad, serveCommand)
			if err == nil || !strings.Contains(err.Error(), serveErr.Error()) {
				t.Errorf("err = %v, want one containing %q", err, serveErr)
			}
		})
	}
}
