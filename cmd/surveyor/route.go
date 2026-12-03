// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/go-steer/surveyor/internal/route"
	"github.com/go-steer/surveyor/internal/source"
)

// routeCmd prints the lane each pull request would be reviewed in, without
// reviewing: `surveyor route --repo owner/name 1601 1602`. --config tries a
// .github/surveyor.yaml before it lands; by default each pull request's
// base commit supplies it, as in serve.
func routeCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("route", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "repository, owner/name")
	cfgFile := fs.String("config", "", "routing config to use instead of each base commit's "+route.ConfigFile)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" || fs.NArg() == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: surveyor route --repo owner/name [--config file] PR...")
		return 2
	}
	var fixed *route.Config
	if *cfgFile != "" {
		data, err := os.ReadFile(*cfgFile)
		if err != nil {
			return fail(stderr, err)
		}
		c, err := route.ParseConfig(data)
		if err != nil {
			return fail(stderr, err)
		}
		fixed = &c
	}
	src := &source.Client{Token: githubToken(ctx)}
	failed := 0
	for _, a := range fs.Args() {
		n, err := strconv.Atoi(a)
		if err != nil || n <= 0 {
			return fail(stderr, fmt.Errorf("%q is not a pull request number", a))
		}
		p, err := src.FetchPR(ctx, *repo, n)
		if err != nil {
			_, _ = fmt.Fprintf(stdout, "#%d\terror: %v\n", n, err)
			failed++
			continue
		}
		var cfg route.Config
		if fixed != nil {
			cfg = *fixed
		} else {
			data, err := src.FileAt(ctx, *repo, p.BaseSHA, route.ConfigFile)
			if err != nil {
				_, _ = fmt.Fprintf(stdout, "#%d\terror: %v\n", n, err)
				failed++
				continue
			}
			var cerr error
			if cfg, cerr = route.ParseConfig(data); cerr != nil {
				// As serve does: ignore a broken base config, say so, and
				// route by the built-in rules.
				cfg = route.Config{}
				d := route.Route(p.Diff, p.Labels, cfg)
				d.Reasons = append(d.Reasons, "ignored "+route.ConfigFile+": "+cerr.Error())
				_, _ = fmt.Fprintf(stdout, "#%d\t%d lines\t%d dirs\t%s\n", n, d.Lines, d.Directories, d)
				continue
			}
		}
		d := route.Route(p.Diff, p.Labels, cfg)
		_, _ = fmt.Fprintf(stdout, "#%d\t%d lines\t%d dirs\t%s\n", n, d.Lines, d.Directories, d)
	}
	if failed > 0 {
		_, _ = fmt.Fprintf(stderr, "surveyor route: %d of %d pull requests could not be routed\n", failed, fs.NArg())
		return 1
	}
	return 0
}
