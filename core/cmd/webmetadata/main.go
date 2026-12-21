// Command webmetadata generates the static public client document for a PWA build.
package main

import (
	"tangled.org/agbocsardi.com/sippy/core/browser"
	"log"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: webmetadata <origin> [scope]")
	}
	scope := ""
	if len(os.Args) >= 3 {
		scope = os.Args[2]
	}
	c, err := browser.NewWithScope(os.Args[1], scope)
	if err != nil {
		log.Fatal(err)
	}
	b, err := c.Metadata()
	if err != nil {
		log.Fatal(err)
	}
	os.Stdout.Write(b)
}
