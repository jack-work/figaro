package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/sdk"
)

func main() {
	run := os.Getenv("FIGARO_RUNTIME_DIR")
	if run == "" || !filepath.IsAbs(run) || filepath.Clean(run) == "/run/user/1000/figaro" {
		panic("an isolated runtime dir is required")
	}
	cli, err := sdk.DialAngelus(transport.Endpoint{Scheme: "unix", Address: filepath.Join(run, "angelus.sock")})
	if err != nil {
		panic(err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	name := fmt.Sprintf("bench-%d", time.Now().UnixNano())
	if _, err := cli.Configure(ctx, rpc.ConfigureRequest{Outfit: name, Body: "[system]\nprovider = \"gateway\"\nmodel = \"auto\"\n"}); err != nil {
		panic(err)
	}
}
