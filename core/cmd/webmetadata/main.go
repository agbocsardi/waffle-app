// Command webmetadata generates the static public client document for a PWA build.
package main

import (
	"github.com/agbocsardi/waffle-app/core/browser"
	"log"
	"os"
)

func main() {
	c, err := browser.New(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	b, err := c.Metadata()
	if err != nil {
		log.Fatal(err)
	}
	os.Stdout.Write(b)
}
