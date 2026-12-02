package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"josjis/internal/iac"
)

// export writes the sites and settings of the panel to a JSON file, without secrets.
func (e *Env) export(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	var o opts
	o.register(fs)
	out := fs.String("out", "josjis.json", "file to write; - prints to the terminal")
	over := fs.Bool("overwrite", false, "replace the file if it exists")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: josjis export [--out FILE] [--overwrite]")
	}
	c, err := e.client(&o)
	if err != nil {
		return err
	}
	live, err := iac.ReadLive(ctx, c)
	if serr := c.SaveIfChanged(); err == nil {
		err = serr
	}
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(iac.Export(live), "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if *out == "-" {
		_, err = e.Stdout.Write(b)
		return err
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if *over {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	fh, err := os.OpenFile(*out, flags, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s exists; use --overwrite to replace it", *out)
		}
		return err
	}
	if _, err := fh.Write(b); err != nil {
		_ = fh.Close()
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}
	for _, w := range live.Warnings {
		fmt.Fprintln(e.Stderr, "warning:", w)
	}
	fmt.Fprintf(e.Stdout, "Wrote %d sites to %s (no secrets: see the notice at the top of the file).\n", len(live.Sites), *out)
	return nil
}

// apply plans, and with --dry-run=false carries out, the changes a file describes.
func (e *Env) apply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	var o opts
	o.register(fs)
	file := fs.String("file", "josjis.json", "the file to apply; - reads standard input")
	dry := fs.Bool("dry-run", true, "only show the plan; use --dry-run=false to make the changes")
	prune := fs.Bool("prune", false, "also delete what the file's \"managed\" list names and \"sites\" no longer has")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: josjis apply [--file FILE] [--dry-run=false] [--prune --yes]")
	}
	r := e.Stdin
	if *file != "-" {
		fh, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer fh.Close()
		if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() {
			return errors.New("the file must be a regular file")
		}
		r = fh
	}
	f, err := iac.Parse(r)
	if err != nil {
		return err
	}
	if *prune && f.Managed == nil {
		return errors.New("--prune needs a \"managed\" list in the file (josjis export writes one)")
	}
	c, err := e.client(&o)
	if err != nil {
		return err
	}
	viaToken := c.Token != ""
	live, err := iac.ReadLive(ctx, c)
	if err != nil {
		_ = c.SaveIfChanged()
		return err
	}
	plan := iac.BuildPlan(f, live, *prune)
	iac.WritePlan(e.Stdout, plan, viaToken)
	calls, owner, deletes := plan.Counts()
	if *dry {
		fmt.Fprintf(e.Stdout, "\nDry run: %d change(s) would be made, %d need the owner in the panel. Nothing was changed. Add --dry-run=false to apply.\n", calls, owner)
		return nil
	}
	if deletes > 0 && !o.yes {
		return iac.ErrNeedYes
	}
	if plan.Weakening() > 0 && !o.yes {
		return iac.ErrNeedYesWeaken
	}
	if calls == 0 {
		return nil
	}
	fmt.Fprintln(e.Stdout)
	res, err := iac.Execute(ctx, c, plan, viaToken)
	iac.WriteOutcomes(e.Stdout, res)
	if serr := c.SaveIfChanged(); err == nil {
		err = serr
	}
	return err
}
