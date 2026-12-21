// Command switchctl manages switches through a console and a JSON API.
package main

import (
	"github.com/cavanaug/switchctl/internal/switchcli"
	"github.com/cavanaug/switchctl/internal/version"
)

func main() {
	switchcli.Main(version.Current())
}
