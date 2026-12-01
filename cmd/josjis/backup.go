package main

import (
	"compress/gzip"
	"encoding/base64"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"josjis/internal/backupcrypt"
)

// runBackupDecrypt turns a backup file back into its original data (a tar
// archive or an SQL dump). It needs no panel and no agent, so a backup can be
// restored on any machine that has the key.
func runBackupDecrypt(args []string) error {
	fs := flag.NewFlagSet("backup-decrypt", flag.ContinueOnError)
	keyFile := fs.String("key", "", "file holding the backup key (base64 text, or 32 raw bytes)")
	in := fs.String("in", "", "the .jjbk backup file")
	out := fs.String("out", "-", "where to write the result, or - for standard output")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if *keyFile == "" || *in == "" {
		return usageError("give --key and --in")
	}
	raw, err := os.ReadFile(*keyFile)
	if err != nil {
		return err
	}
	key := raw
	if len(raw) != backupcrypt.KeySize {
		key, err = base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(key) != backupcrypt.KeySize {
			return errors.New("the key file is not a backup key")
		}
	}
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	dec, err := backupcrypt.NewReader(f, key)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		return errors.New("the backup is damaged or the key is wrong")
	}
	var w io.Writer = os.Stdout
	if *out != "-" {
		o, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer o.Close()
		w = o
	}
	if _, err := io.Copy(w, gz); err != nil {
		return errors.New("the backup is damaged or the key is wrong; the output is incomplete")
	}
	return nil
}
