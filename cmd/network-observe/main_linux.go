// network-observe reads local Linux sysfs without configuring devices.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/buildinfo"
	"github.com/avaargsh/compute-control-panel/internal/observation"
)

func run(ctx context.Context, args []string, out io.Writer) error {
	if buildinfo.VersionRequested(args) {
		if len(args) != 1 {
			return errors.New("-version must be used alone")
		}
		fmt.Fprintln(out, buildinfo.Line("network-observe"))
		return nil
	}
	flags := flag.NewFlagSet("network-observe", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("sysfs-root", "/sys", "trusted Linux sysfs mount or offline fixture root")
	rdmaInterval := flags.Duration("rdma-interval", 0, "two-read RDMA standard counter window (100ms to 30s; zero keeps inventory)")
	diagnose := flags.Bool("rdma-diagnose", false, "include read-only RDMA evidence diagnostics (requires -rdma-interval)")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if flags.NArg() != 0 || *root == "" {
		return errors.New("unexpected positional arguments or empty sysfs root")
	}
	if *diagnose && *rdmaInterval == 0 {
		return errors.New("RDMA diagnostics require -rdma-interval")
	}
	if *rdmaInterval != 0 {
		if *rdmaInterval < 100*time.Millisecond || *rdmaInterval > 30*time.Second {
			return errors.New("RDMA interval must be between 100ms and 30s")
		}
		if *diagnose {
			report, err := observation.CollectRDMADiagnostics(ctx, *root, *rdmaInterval)
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(report)
		}
		window, err := observation.CollectRDMACounterWindow(ctx, *root, *rdmaInterval)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(window)
	}
	snapshot, err := observation.CollectNetworkSysfs(ctx, *root)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(snapshot)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "network-observe: read-only observation failed:", err)
		os.Exit(1)
	}
}
