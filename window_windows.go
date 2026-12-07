//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	procGetDpiForSystem  = user32.NewProc("GetDpiForSystem")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procFindWindowW      = user32.NewProc("FindWindowW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procMessageBoxW      = user32.NewProc("MessageBoxW")
	shell32              = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW    = shell32.NewProc("ShellExecuteW")
)

// platformOpen opens a .torrent file or magnet link with its default app.
func platformOpen(target string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	file, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r, _, _ := procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, 1)
	switch {
	case r > 32:
		return nil
	case r == 31 || r == 27: // SE_ERR_NOASSOC, SE_ERR_ASSOCINCOMPLETE
		return errNoApp
	default:
		return fmt.Errorf("Windows couldn't open it (code %d)", r)
	}
}

const windowTitle = "Torrent Checker"

// openWindow shows the app in its own window using Windows' built-in WebView2
// (the Edge engine). Returns false if WebView2 isn't available.
func openWindow(url string) bool {
	dpi := uintptr(96)
	if procGetDpiForSystem.Find() == nil {
		if d, _, _ := procGetDpiForSystem.Call(); d > 0 {
			dpi = d
		}
	}
	w := uint(1240 * dpi / 96)
	h := uint(820 * dpi / 96)
	sw, _, _ := procGetSystemMetrics.Call(0) // SM_CXSCREEN
	sh, _, _ := procGetSystemMetrics.Call(1) // SM_CYSCREEN
	if sw > 0 && w > uint(sw)*92/100 {
		w = uint(sw) * 92 / 100
	}
	if sh > 0 && h > uint(sh)*88/100 {
		h = uint(sh) * 88 / 100
	}

	dataPath := filepath.Join(os.Getenv("LOCALAPPDATA"), "TorrentChecker", "WebView2")
	view := webview2.NewWithOptions(webview2.WebViewOptions{
		DataPath:  dataPath,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  windowTitle,
			Width:  w,
			Height: h,
			IconId: 1,
			Center: true,
		},
	})
	if view == nil {
		// The library already made an empty window before WebView2 failed; close it.
		cls, _ := syscall.UTF16PtrFromString("webview")
		title, _ := syscall.UTF16PtrFromString(windowTitle)
		if hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title))); hwnd != 0 {
			procDestroyWindow.Call(hwnd)
		}
		return false
	}
	defer view.Destroy()
	view.SetSize(int(760*dpi/96), int(520*dpi/96), webview2.HintMin)
	view.Navigate(url)
	view.Run()
	return true
}

func openBrowser(url string) {
	exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func showError(msg string) bool {
	m, _ := syscall.UTF16PtrFromString(msg)
	t, _ := syscall.UTF16PtrFromString(windowTitle)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x10)
	return true
}
