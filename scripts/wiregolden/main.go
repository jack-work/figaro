package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/wireshape"
)

const goldenPath = "api/rpc/testdata/wire_shape/release.json"

func main() {
	version := flag.String("version", "", "the release being cut, X.Y.Z")
	check := flag.Bool("check", false, "refuse or accept the cut without writing the golden")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/wiregolden -version X.Y.Z [-check]   (from the repo root; scripts/release.sh runs it)")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *version == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := cut(".", *version, *check); err != nil {
		fmt.Fprintln(os.Stderr, "wiregolden:", err)
		os.Exit(1)
	}
}

func cut(root, version string, check bool) error {
	path := filepath.Join(root, goldenPath)
	golden, err := wireshape.Load(path)
	if err != nil {
		return err
	}
	now, err := wireshape.Scan(filepath.Join(root, "api", "rpc"))
	if err != nil {
		return err
	}
	now.Protocol = rpc.ProtocolVersion
	next, err := wireshape.Cut(golden, now, version)
	if err != nil || check {
		return err
	}
	return wireshape.Save(path, next)
}
