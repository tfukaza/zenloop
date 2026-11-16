package wordid_test

import (
	"fmt"

	"github.com/tfukaza/zenloop/sdk/wordid"
)

func ExampleGenerator() {
	// Keep one generator per session and share its pointer among callers.
	var ids wordid.Generator
	fmt.Println(ids.Next()) // For example, calm-blue-otter-1.
	fmt.Println(ids.Next()) // A fresh triple, or the next number for a repeat.
}
