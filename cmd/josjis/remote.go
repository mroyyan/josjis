package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"time"

	"josjis/internal/s3"
)

// runRemote is what the agent starts, in a sandbox of its own, to copy one
// backup to the remote storage ("remote-put") or to try the settings
// ("remote-test"). It reads the settings from a file the agent binds into the
// sandbox, so the secret key is never on a command line.
func runRemote(mode string, args []string) error {
	fs := flag.NewFlagSet("remote-"+mode, flag.ContinueOnError)
	cred := fs.String("credential", "", "the systemd credential that holds the remote storage settings (JSON)")
	fromStdin := fs.Bool("stdin", false, "the backup arrives on standard input")
	size := fs.Int64("size", 0, "its size in bytes")
	name := fs.String("name", "", "the name it gets in the storage")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" || *cred == "" || strings.ContainsAny(*cred, "/.") {
		return errors.New("the remote storage settings were not given")
	}
	raw, err := os.ReadFile(dir + "/" + *cred)
	if err != nil {
		return errors.New("the remote storage settings could not be read")
	}
	var cfg s3.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return errors.New("the remote storage settings are not valid")
	}
	if err := cfg.Validate(true); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()
	cl := s3.New()
	switch mode {
	case "put":
		if !*fromStdin || *size <= 0 {
			return usageError("give --stdin and --size")
		}
		return scrub(cl.Put(ctx, cfg, *name, io.LimitReader(os.Stdin, *size), *size), cfg)
	case "test":
		body := "Josjis test file. It is deleted again at once.\n"
		if err := cl.Put(ctx, cfg, *name, strings.NewReader(body), int64(len(body))); err != nil {
			return scrub(err, cfg)
		}
		return scrub(cl.Delete(ctx, cfg, *name), cfg)
	}
	return usageError("unknown mode")
}

// scrub makes sure an error never contains the secret.
func scrub(err error, c s3.Config) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, s := range []string{c.SecretKey, c.AccessKey} {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "***")
		}
	}
	return errors.New(msg)
}
