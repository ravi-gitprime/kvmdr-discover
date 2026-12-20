# Local copy of go-pdf/fpdf v0.9.0

Copied from github.com/go-pdf/fpdf v0.9.0 (MIT licence, see LICENSE): the package
sources without tests, examples or contrib. KVMDR Discover uses it through a
replace line in go.mod.

Changes, all in attachments.go and def.go, marked "KVMDR patch":

1. Document attachments are listed under their real file names. Upstream keys the
   name tree as "Attachement1", "Attachement2" and leaves /F empty, so some PDF
   readers show those names instead of the file name.
2. Each attachment carries its media type (/Subtype), from the file extension.
