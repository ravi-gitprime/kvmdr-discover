module github.com/ravi-gitprime/kvmdr-discover

go 1.24.7

require github.com/go-pdf/fpdf v0.9.0

require (
	github.com/google/uuid v1.6.0 // indirect
	github.com/vmware/govmomi v0.54.0
)

replace github.com/go-pdf/fpdf => ./third_party/fpdf
