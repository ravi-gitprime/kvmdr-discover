// Package assets holds the fonts and logos built into Discover.
//
// Bricolage Grotesque and Hanken Grotesk are the KVMDR brand fonts. The Noto Sans
// JP and KR files are subsets made by tools/fonts/build.sh: the regular weights
// cover JIS X 0208 and KS X 1001 so names typed by customers print, the bold
// weights cover only the words Discover itself prints. All are under the SIL Open
// Font License 1.1 (see the licenses folder).
package assets

import (
	"embed"
	"io/fs"
)

//go:embed files
var files embed.FS

// Files is the asset tree with the "files" prefix removed.
var Files, _ = fs.Sub(files, "files")

// Must reads one asset and panics if it is missing (a build mistake).
func Must(name string) []byte {
	b, err := fs.ReadFile(Files, name)
	if err != nil {
		panic("assets: " + err.Error())
	}
	return b
}
