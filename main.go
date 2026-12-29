package main

import (
	"flag"
	"log"
	"net/http"
	"time"
)

func main() {
	bind := flag.String("listen", "127.0.0.1:8080", "test-only listen address")
	file := flag.String("scenario", "", "path to read-only scenario JSON")
	flag.Parse()
	if *file == "" {
		log.Fatal("-scenario is required")
	}
	s, err := loadScenario(*file)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{
		Addr: *bind, Handler: handler(s),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 4 * time.Minute, IdleTimeout: 10 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}
	log.Printf("fixture listening on %s", *bind)
	log.Fatal(srv.ListenAndServe())
}
