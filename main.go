package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	go cleanSentDir()
	app := newApp()
	if len(os.Args) > 1 { // files dropped onto the exe
		app.addJobs(gatherJobs(os.Args[1:], false))
	}
	srv, err := startServer(app)
	if err != nil {
		fatal("Torrent Checker couldn't start: " + err.Error())
		return
	}
	if openWindow(srv.url()) {
		return // window closed
	}
	// No built-in browser engine: use the default web browser instead and keep
	// running while that tab is open.
	openBrowser(srv.url())
	for {
		time.Sleep(5 * time.Second)
		app.mu.Lock()
		idle := time.Since(app.lastSeen)
		app.mu.Unlock()
		if idle > 90*time.Second {
			return
		}
	}
}

func fatal(msg string) {
	if !showError(msg) {
		fmt.Fprintln(os.Stderr, msg)
	}
}
