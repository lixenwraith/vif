package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
)

func main() {
	port := flag.Int("port", 8080, "port to listen on, on this machine's loopback alone")
	dir := flag.String("dir", "", "directory to serve")
	flag.Parse()
	if *dir == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	fmt.Printf("Serving %q on http://%s\n", *dir, addr)
	fmt.Printf("Ctrl+C to stop\n")

	http.Handle("/", http.FileServer(http.Dir(*dir)))
	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("HTTP server crashed: %v", err)
	}
}
