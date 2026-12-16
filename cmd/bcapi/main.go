package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/twisted1g/blockchain/internal/httpapi"
	"github.com/twisted1g/blockchain/internal/nodeapi"
	"github.com/twisted1g/blockchain/internal/posclient"
	"github.com/twisted1g/blockchain/internal/rpcclient"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	rpc := flag.String("rpc", "", "node RPC URL (default depends on backend)")
	engine := flag.String("backend", "pos", "node backend: pos or cometbft")
	timeout := flag.Duration("timeout", 15*time.Second, "node request timeout")
	origins := flag.String("cors-origins", "", "comma-separated allowed browser origins")
	var topologyNodes []string
	flag.Func("topology-node", "monitored PoS node as name=RPC_URL (repeatable)", func(value string) error {
		topologyNodes = append(topologyNodes, value)
		return nil
	})
	flag.Parse()
	if *timeout <= 0 {
		log.Fatal("timeout must be positive")
	}
	var client nodeapi.Backend
	var err error
	switch *engine {
	case "pos":
		if *rpc == "" {
			*rpc = "http://127.0.0.1:8081"
		}
		primary, primaryErr := posclient.New(*rpc)
		if primaryErr != nil {
			log.Fatal(primaryErr)
		}
		client, err = posclient.NewNetwork(primary, topologyNodes)
	case "cometbft":
		if len(topologyNodes) != 0 {
			log.Fatal("topology-node requires the pos backend")
		}
		if *rpc == "" {
			*rpc = "http://127.0.0.1:26657"
		}
		client, err = rpcclient.New(*rpc)
	default:
		log.Fatal("backend must be pos or cometbft")
	}
	if err != nil {
		log.Fatal(err)
	}
	allowed := strings.Split(*origins, ",")
	for i := range allowed {
		allowed[i] = strings.TrimSpace(allowed[i])
	}
	server := &http.Server{
		Addr: *listen, Handler: httpapi.New(client, *timeout, allowed),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: *timeout + 10*time.Second, IdleTimeout: 60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
			log.Print(err)
		}
	}
}
