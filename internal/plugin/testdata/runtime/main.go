// SPDX-License-Identifier: Apache-2.0

// A step that uses the recovery environment in the way its config says.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/spec"
)

func main() {
	plugin.Adapter{Name: "bad.step", Kind: "step", Version: "1", Idempotent: true, Run: run}.Main()
}

func run(ctx context.Context, p plugin.Params) error {
	var cfg struct{ Mode, Image, Source, Path, Target string }
	if err := json.Unmarshal(p.Config, &cfg); err != nil {
		return err
	}
	rt := p.Runtime()
	exec := func(in *plugin.Input) error {
		r, err := rt.Exec(ctx, plugin.ExecParams{Service: "db", Command: []string{"load"}, Stdin: in})
		if err == nil && (r.ExitCode != 3 || string(r.Stdout) != "out\x00") {
			err = spec.NewError(spec.CodeAssertionFailed, "another result arrived")
		}
		return err
	}
	switch cfg.Mode {
	case "all":
		if p.Credentials["key"] != "secret" {
			return spec.NewError(spec.CodeConfigInvalid, "the credential is missing")
		}
		if err := os.WriteFile(filepath.Join(p.Output, "made"), []byte("made here"), 0o600); err != nil {
			return err
		}
		err := errors.Join(rt.StartService(ctx, plugin.StartServiceParams{Name: "db", Image: cfg.Image, Command: []string{"serve"}, Env: map[string]string{"A": "b"},
			Files: []plugin.ServiceFiles{{Path: "existing", Target: "/in"}}, Scratch: []plugin.Scratch{{Target: "/data", Bytes: 1 << 20}},
			Disk: []plugin.Scratch{{Target: "/big", Bytes: 2 << 20}}, Aliases: []string{"db.example.com"}}),
			rt.WaitPort(ctx, "db", 5432),
			exec(&plugin.Input{Artifact: cfg.Source}), exec(&plugin.Input{File: "existing"}), exec(&plugin.Input{Output: "made"}), exec(&plugin.Input{Text: "typed"}))
		answer, xerr := rt.Exchange(ctx, plugin.ExchangeParams{Service: "db", Port: 5432, Request: []byte("ping")})
		if string(answer) != "pong" {
			xerr = errors.Join(xerr, spec.NewError(spec.CodeAssertionFailed, "another answer arrived"))
		}
		return errors.Join(err, xerr)
	case "large":
		_, err := rt.Exchange(ctx, plugin.ExchangeParams{Service: "db", Port: 80, Request: make([]byte, 1<<20)})
		return err
	case "crowd":
		for range 100 {
			go rt.Exec(ctx, plugin.ExecParams{Service: "db", Command: []string{"hang"}})
		}
		<-ctx.Done()
		return ctx.Err()
	case "parallel":
		var wg sync.WaitGroup
		all := make([]error, 20)
		for i := range all {
			wg.Go(func() { all[i] = exec(&plugin.Input{Text: "typed"}) })
		}
		wg.Wait()
		return errors.Join(all...)
	case "start":
		return rt.StartService(ctx, plugin.StartServiceParams{Name: "db", Image: cfg.Image, Files: []plugin.ServiceFiles{{Path: "existing", Target: cfg.Target}}})
	case "other-image":
		return rt.StartService(ctx, plugin.StartServiceParams{Name: "db", Image: cfg.Image + "0"})
	case "swallow":
		rt.StartService(ctx, plugin.StartServiceParams{Name: "db", Image: cfg.Image + "0"})
		return nil
	case "artifact":
		return exec(&plugin.Input{Artifact: "other"})
	case "file":
		return exec(&plugin.Input{File: cfg.Path})
	case "output":
		return exec(&plugin.Input{Output: cfg.Path})
	case "two":
		return exec(&plugin.Input{File: "existing", Text: "x"})
	case "gzip":
		return exec(&plugin.Input{File: "existing", Gzip: true})
	case "port":
		return rt.WaitPort(ctx, "db", 1<<16)
	case "hang":
		_, err := rt.Exec(ctx, plugin.ExecParams{Service: "db", Command: []string{"hang"}})
		return err
	}
	return errors.New("unknown mode")
}
