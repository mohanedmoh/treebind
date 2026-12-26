/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package leak finds a credential in what somebody answered to a call that was made with it. A service, a Git host or a proxy before one
// can say back what it was sent, and what is said goes to the log, the status of the Treebind and the events (docs/adr/0049).
package leak

import (
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// LeftOut stands for a text that holds the credential of the call.
const LeftOut = "(left out: it holds the credential that the call was made with)"

// piece is how many characters in a row of a secret leave a text out.
const piece = 8

// Holds says whether the text holds a secret, or piece characters in a row of one. A text can hold the secret in another way
// than it was sent: with the escapes of a URL, of JSON or of HTML, with a zero byte after each letter, in lines, in capitals, or cut. So
// both are compared as the characters that can be seen, and as the letters and digits alone, before and after the escapes are read. An
// encoding that changes the characters, such as base64, is not seen through.
func Holds(text string, secrets []string) bool {
	for _, said := range []string{text, unescaped(text)} {
		for _, kept := range []func(rune) bool{visible, letterOrDigit} {
			said := only(said, kept)
			pieces := make(map[string]struct{}, len(said))
			for _, p := range piecesOf(said) {
				pieces[string(p)] = struct{}{}
			}
			if slices.ContainsFunc(secrets, func(s string) bool {
				secret := only(s, kept)
				if len(secret) < piece {
					return len(secret) > 0 && strings.Contains(string(said), string(secret))
				}
				return slices.ContainsFunc(piecesOf(secret), func(p []rune) bool { _, there := pieces[string(p)]; return there })
			}) {
				return true
			}
		}
	}
	return false
}

// piecesOf returns every piece characters in a row of the text.
func piecesOf(text []rune) [][]rune {
	pieces := make([][]rune, 0, len(text))
	for i := range len(text) - piece + 1 {
		pieces = append(pieces, text[i:i+piece])
	}
	return pieces
}

// only returns the characters of the text that are kept, in lower case.
func only(text string, kept func(rune) bool) []rune {
	return []rune(strings.Map(func(r rune) rune {
		if !kept(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, text))
}

func visible(r rune) bool { return unicode.IsPrint(r) && r != ' ' }

func letterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// escape is a byte in a URL, and a character in JSON or in the code of a program.
var escape = regexp.MustCompile(`(?i)%([0-9a-f]{2})|\\u([0-9a-f]{4})|\\x([0-9a-f]{2})`)

// unescaped returns the text with its escapes read, whichever they are.
func unescaped(text string) string {
	return html.UnescapeString(escape.ReplaceAllStringFunc(text, func(found string) string {
		digits := strings.TrimLeft(found, `%\uUxX`)
		if len(digits) == 2 {
			code, _ := strconv.ParseUint(digits, 16, 8)
			return string([]byte{byte(code)})
		}
		code, _ := strconv.ParseUint(digits, 16, 16)
		return string(rune(code))
	}))
}
