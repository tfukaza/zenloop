package testkit

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// occurrences counts how many times target appears in err's tree of wrapped
// and joined errors.
func Occurrences(err, target error) int {
	if err == nil {
		return 0
	}
	if err == target {
		return 1
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		count := 0
		for _, inner := range wrapped.Unwrap() {
			count += Occurrences(inner, target)
		}
		return count
	case interface{ Unwrap() error }:
		return Occurrences(wrapped.Unwrap(), target)
	}
	return 0
}

// promptSections checks section boundaries independently of the renderer and
// collects decoded text without depending on the sections' nested markup.
func PromptSections(prompt string) (map[string]string, error) {
	decoder := xml.NewDecoder(strings.NewReader("<root>" + prompt + "</root>"))
	want := []string{"system-prompt", "working-directory"}
	sections := make(map[string]string)
	depth, index := 0, 0
	section := ""
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			if depth == 1 {
				if index >= len(want) || token.Name.Local != want[index] || token.Name.Space != "" {
					return nil, fmt.Errorf("unexpected section %q at index %d", token.Name.Local, index)
				}
				section = token.Name.Local
				sections[section] = ""
				index++
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 1 {
				section = ""
			}
		case xml.CharData:
			if section != "" {
				sections[section] += string(token)
			} else if strings.TrimSpace(string(token)) != "" {
				return nil, fmt.Errorf("text outside prompt sections")
			}
		}
	}
	if index == 0 {
		return nil, errors.New("missing system guidance section")
	}
	return sections, nil
}
