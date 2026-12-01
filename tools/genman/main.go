// Command genman writes lode's man page, lode(1), generated from the CLI's
// own definitions (cli.ManPage). `make man` and the release build run it;
// the page is not committed. A path ending in .gz is gzipped (without a
// name or time stamp, so the output is reproducible).
//
//	go run ./tools/genman -o manpages/lode.1.gz -version 0.1.0 -date 2026-12-01
//	go run ./tools/genman -o - | mandoc -a
package main

import (
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aurelius15/lode/internal/cli"
)

func main() {
	out := flag.String("o", "manpages/lode.1.gz", `output file; "-" for standard output`)
	version := flag.String("version", "dev", "version shown in the page footer")
	date := flag.String("date", time.Now().UTC().Format(time.DateOnly), "date shown in the page footer (YYYY-MM-DD; longer values are cut)")
	flag.Parse()
	if err := write(*out, *version, *date); err != nil {
		fmt.Fprintln(os.Stderr, "genman:", err)
		os.Exit(1)
	}
}

func write(out, version, date string) error {
	if len(date) > len(time.DateOnly) {
		date = date[:len(time.DateOnly)] // an RFC 3339 commit date
	}
	page := []byte(cli.ManPage(strings.TrimPrefix(version, "v"), date))
	if out == "-" {
		_, err := os.Stdout.Write(page)
		return err
	}
	if strings.HasSuffix(out, ".gz") {
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			return err
		}
		if _, err := zw.Write(page); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		page = buf.Bytes()
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	return os.WriteFile(out, page, 0o644)
}
