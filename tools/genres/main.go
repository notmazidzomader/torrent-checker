// Command genres builds rsrc_windows_amd64.syso: the app icon, a DPI-aware
// manifest and version info, which Go links into the Windows exe.
//
//	cd tools/genres && go mod tidy
//	go run . ../../assets/icon.png ../../rsrc_windows_amd64.syso 1.0.0.0
package main

import (
	"image/png"
	"log"
	"os"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	f, err := os.Open(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	img, err := png.Decode(f)
	if err != nil {
		log.Fatal(err)
	}
	icon, err := winres.NewIconFromResizedImage(img, nil)
	if err != nil {
		log.Fatal(err)
	}
	rs := &winres.ResourceSet{}
	rs.SetIcon(winres.ID(1), icon)
	rs.SetManifest(winres.AppManifest{
		Identity:            winres.AssemblyIdentity{Name: "TorrentChecker"},
		Description:         "Torrent Checker",
		DPIAwareness:        winres.DPIPerMonitorV2,
		UseCommonControlsV6: true,
		ExecutionLevel:      winres.AsInvoker,
	})
	ver := "1.0.0.0"
	if len(os.Args) > 3 {
		ver = os.Args[3]
	}
	vi := version.Info{}
	vi.SetFileVersion(ver)
	vi.SetProductVersion(ver)
	vi.Set(0, version.ProductName, "Torrent Checker")
	vi.Set(0, version.FileDescription, "Torrent Checker - checks whether torrents will download")
	vi.Set(0, version.OriginalFilename, "TorrentChecker.exe")
	vi.Set(0, version.LegalCopyright, "Copyright (c) 2026 Mazid. MIT License.")
	vi.Set(0, version.CompanyName, "Mazid")
	rs.SetVersionInfo(vi)
	out, err := os.Create(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()
	if err := rs.WriteObject(out, winres.ArchAMD64); err != nil {
		log.Fatal(err)
	}
}
