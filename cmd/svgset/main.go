// Command svgset draws the SVG images that review comments link to, by asking a
// model through OpenRouter, and writes only the ones that pass the validator.
//
// It is run by a person, once per version of the set, and the result is
// reviewed and committed. Nothing calls it during a review.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/svgset"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "svgset:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer, getenv func(string) string) error {
	fs := flag.NewFlagSet("svgset", flag.ContinueOnError)
	model := fs.String("model", "", "OpenRouter model id that draws the images (required, no default)")
	dir := fs.String("out", filepath.Join("website", "assets", "review", svgset.Version), "directory the files are written to")
	only := fs.String("only", "", "comma-separated image names; default is the whole set")
	list := fs.Bool("list", false, "print the names in the set and stop")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *list {
		for _, s := range svgset.Specs {
			_, _ = fmt.Fprintf(out, "%s\t%s\n", s.Name, s.Brief)
		}
		return nil
	}

	specs, err := choose(*only)
	if err != nil {
		return err
	}

	// Checked before the first call: a name that cannot be written is found
	// out after the model has been paid for it otherwise.
	var todo []svgset.Spec
	for _, s := range specs {
		path := filepath.Join(*dir, s.Name+".svg")
		if _, err := os.Stat(path); err == nil {
			_, _ = fmt.Fprintf(out, "skip %s: %s exists; a new drawing goes in a new version\n", s.Name, path)
			continue
		}
		todo = append(todo, s)
	}
	if len(todo) == 0 {
		return nil
	}

	key := strings.TrimSpace(getenv("OPENROUTER_API_KEY"))
	if key == "" {
		return errors.New("OPENROUTER_API_KEY is not set")
	}
	if strings.TrimSpace(*model) == "" {
		return errors.New("-model is required: pass the OpenRouter id of the model to draw with")
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", *dir, err)
	}

	client := svgset.OpenRouter{Key: key, Model: strings.TrimSpace(*model)}
	var failed []string
	for _, s := range todo {
		svg, err := svgset.Generate(ctx, client, s)
		if err != nil {
			_, _ = fmt.Fprintf(out, "FAIL %s: %v\n", s.Name, err)
			failed = append(failed, s.Name)
			continue
		}
		path := filepath.Join(*dir, s.Name+".svg")
		// O_EXCL, not WriteFile: the stat above is a courtesy, and this is
		// what makes overwriting a published image impossible.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		if _, err := f.Write(append(svg, '\n')); err != nil {
			_ = f.Close()
			return fmt.Errorf("write %s: %w", path, err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		_, _ = fmt.Fprintf(out, "wrote %s (%d bytes)\n", path, len(svg))
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d image(s) were refused: %s", len(failed), strings.Join(failed, ", "))
	}
	return nil
}

// choose resolves -only against the set, so a typo is an error and not an
// empty run that looks like success.
func choose(only string) ([]svgset.Spec, error) {
	if strings.TrimSpace(only) == "" {
		return svgset.Specs, nil
	}
	byName := map[string]svgset.Spec{}
	for _, s := range svgset.Specs {
		byName[s.Name] = s
	}
	var out []svgset.Spec
	for _, name := range strings.Split(only, ",") {
		name = strings.TrimSpace(name)
		s, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("-only names %q, which is not in the set (see -list)", name)
		}
		out = append(out, s)
	}
	return out, nil
}
