// This go.mod is a fence, not a build file: it stops `go test ./...` /
// `go vet ./...` run from the server repo from walking into this folder and
// compiling db/, esp/ and main/ as packages of their own. The real build maps
// these sources into the server's packages with -overlay (mod-rebuild.ps1).
module gurimoon-mod-scc

go 1.24.0
