// Command wsprobe connects to a WebSocket URL and prints the first text
// message. It is a small test helper for the VM template tests.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/coder/websocket"
)

func main() {
	url := flag.String("url", "", "WebSocket URL")
	insecure := flag.Bool("insecure", false, "skip TLS certificate verification")
	timeout := flag.Duration("timeout", 10*time.Second, "overall timeout")
	flag.Parse()
	if *url == "" {
		fmt.Fprintln(os.Stderr, "wsprobe: --url is required")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	client := &http.Client{}
	if *insecure {
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	}
	ws, _, err := websocket.Dial(ctx, *url, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		fmt.Fprintf(os.Stderr, "wsprobe: dial: %v\n", err)
		os.Exit(1)
	}
	defer ws.CloseNow()
	typ, data, err := ws.Read(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wsprobe: read: %v\n", err)
		os.Exit(1)
	}
	if typ != websocket.MessageText {
		fmt.Fprintln(os.Stderr, "wsprobe: expected a text message")
		os.Exit(1)
	}
	os.Stdout.Write(data)
	os.Stdout.Write([]byte{'\n'})
}
