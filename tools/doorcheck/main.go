// Command doorcheck is the door of the target node with a fixed policy, for the cluster
// test tools/door_e2e.py: it lets the pod of one node write into one directory. It prints
// "FINGERPRINT <hex>" on the first line of its standard output. It is a test tool, not
// shipped, and the real policy (the state of a move, section 5.5) is not here.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/zystem/xfsprovisioner/internal/door"
)

func main() {
	listen := flag.String("listen", ":8443", "address of the door")
	incoming := flag.String("incoming", "", "directory the sender may write into")
	node := flag.String("expect-node", "", "the only node whose pods may write")
	rsync := flag.String("rsync", "/tmp/rsync", "the rsync binary")
	temp := flag.String("temp", "/tmp", "where the session configurations go")
	audience := flag.String("audience", "xfsprovisioner-move", "audience of the token")
	flag.Parse()
	if *incoming == "" || *node == "" {
		fmt.Fprintln(os.Stderr, "--incoming and --expect-node are required")
		os.Exit(2)
	}
	rc, err := rest.InClusterConfig()
	must(err)
	cs, err := kubernetes.NewForConfig(rc)
	must(err)
	cert, pin, err := door.NewCertificate(time.Now(), 6*time.Hour)
	must(err)
	ln, err := door.Listen(*listen, cert)
	must(err)
	fmt.Println("FINGERPRINT", pin)
	srv := &door.Server{
		Reviewer:  door.KubeReviewer{Client: cs, Audience: *audience},
		RsyncPath: *rsync, TempDir: *temp,
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Authorize: func(_ context.Context, req door.Request) (door.Session, error) {
			if req.Node != *node {
				return door.Session{}, errors.New("the sender is on node " + req.Node + ", not " + *node)
			}
			return door.Session{Path: *incoming}, nil
		},
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	must(srv.Serve(ctx, ln))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "doorcheck:", err)
		os.Exit(1)
	}
}
