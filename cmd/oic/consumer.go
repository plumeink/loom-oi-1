package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/wyw-ai/loom-oi/internal/servicecmd"
	"gopkg.in/yaml.v3"
)

func (c command) consume(out io.Writer) error {
	allowed := []string{"--connection"}
	cmd := c.args[0]
	n := 2
	switch cmd {
	case "catalog", "subscriptions":
		n = 1
	case "call":
		allowed = append(allowed, "--input", "--request-id")
	}
	if cmd == "catalog" || cmd == "search" {
		allowed = append(allowed, "--cursor", "--limit")
	}
	if e := c.validateFlags(allowed...); e != nil {
		return e
	}
	if len(c.args) != n {
		return fmt.Errorf("%s expects %d arguments", cmd, n-1)
	}
	in := map[string]any{"connection": c.flags["--connection"], "limit": c.flags["--limit"], "cursor": c.flags["--cursor"]}
	if n == 2 {
		in["ref"] = c.args[1]
	}
	switch cmd {
	case "subscribe":
		b, e := os.ReadFile(c.args[1])
		if e != nil {
			return e
		}
		var def map[string]any
		if e = yaml.Unmarshal(b, &def); e != nil || def == nil {
			return errors.New("invalid subscription definition")
		}
		in["definition"] = def
	case "call":
		body, e := c.body()
		if e != nil {
			return e
		}
		in["arguments"] = body
		in["request_id"] = c.flags["--request-id"]
	case "listen":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		sub, e := servicecmd.ManageOIC(c.config, "cli:listen", in)
		if e != nil {
			return e
		}
		in["ref"] = sub["listener_id"]
		defer func() { _, _ = servicecmd.ManageOIC(c.config, "cli:close", in) }()
		enc := json.NewEncoder(out)
		if e = enc.Encode(sub); e != nil {
			return e
		}
		for ctx.Err() == nil {
			next, e := servicecmd.ManageOIC(c.config, "cli:next", in)
			if e != nil {
				return e
			}
			if next["event"] != nil {
				if e = enc.Encode(next["event"]); e != nil {
					return e
				}
			}
		}
		return nil
	}
	return c.manage("cli:"+cmd, in, out)
}
