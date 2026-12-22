package handlers

import (
	"fmt"
	"html/template"
	"strings"

	"zenvosoft.com/weigh-and-dispense-system/internal/platform/fault"
)

type labelPage struct {
	Back, Next string
	Site       string
	Labels     []label
}

type label struct {
	Head, Big string
	Bars      template.HTML
	Code      string
	Lines     []string
}

// code39Bars lists nine elements per character, bar and space in turn; 1 is
// a wide element.
var code39Bars = map[rune]string{
	'0': "000110100", '1': "100100001", '2': "001100001", '3': "101100000", '4': "000110001",
	'5': "100110000", '6': "001110000", '7': "000100101", '8': "100100100", '9': "001100100",
	'A': "100001001", 'B': "001001001", 'C': "101001000", 'D': "000011001", 'E': "100011000",
	'F': "001011000", 'G': "000001101", 'H': "100001100", 'I': "001001100", 'J': "000011100",
	'K': "100000011", 'L': "001000011", 'M': "101000010", 'N': "000010011", 'O': "100010010",
	'P': "001010010", 'Q': "000000111", 'R': "100000110", 'S': "001000110", 'T': "000010110",
	'U': "110000001", 'V': "011000001", 'W': "111000000", 'X': "010010001", 'Y': "110010000",
	'Z': "011010000", '-': "010000101", '.': "110000100", ' ': "011000100", '*': "010010100",
}

// code39 draws a number as a Code 39 barcode. Wide elements are three times
// as wide as narrow ones, with a quiet zone of ten on both sides.
func code39(text string) (template.HTML, error) {
	const narrow, wide, quiet, height = 1, 3, 10, 40
	var bars strings.Builder
	x := quiet
	for i, r := range "*" + text + "*" {
		pattern, ok := code39Bars[r]
		if !ok || r == '*' && i != 0 && i != len(text)+1 {
			return "", fault.Invalid("", "The character %q cannot be printed as a barcode.", r)
		}
		for i, e := range pattern {
			w := narrow
			if e == '1' {
				w = wide
			}
			if i%2 == 0 {
				fmt.Fprintf(&bars, `<rect x="%d" y="0" width="%d" height="%d"/>`, x, w, height)
			}
			x += w
		}
		x += narrow // gap between characters
	}
	x += quiet - narrow
	return template.HTML(fmt.Sprintf(`<svg viewBox="0 0 %d %d" preserveAspectRatio="none" shape-rendering="crispEdges" role="img" aria-label="Barcode %s">%s</svg>`,
		x, height, template.HTMLEscapeString(text), bars.String())), nil
}
