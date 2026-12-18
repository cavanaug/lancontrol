// Command switchctl manages switches through a console and a JSON API.
package main

import "github.com/cavanaug/switchctl/internal/switchcli"

// Release builds set version to the release tag with -ldflags.
var version = switchcli.DevVersion

func main() {
	switchcli.Main(version)
}
