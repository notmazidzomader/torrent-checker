//go:build !windows

package main

import (
	"fmt"
	"os/exec"
)

// Non-Windows builds are only used for development: open the printed address.
func openWindow(url string) bool { return false }

func openBrowser(url string) { fmt.Println("Torrent Checker is running at", url) }

func showError(msg string) bool { return false }

func platformOpen(target string) error { return exec.Command("xdg-open", target).Start() }
