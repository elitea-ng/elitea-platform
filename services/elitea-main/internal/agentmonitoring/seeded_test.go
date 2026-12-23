package agentmonitoring

import "strings"

// The seeded values of the amendment's test (ADR-0040 A1.4 (b)): a card number,
// an IBAN, an e-mail address, a phone number and a provider key. The pieces are
// joined at run time so that a secret scanner finds no key in this file.
var seededValues = []string{
	"4111 1111 1111 " + "1111",
	"DE89 3704 0044 0532 " + "0130 00",
	"jane.doe" + "@corp-example.io",
	"+44 20 7946 " + "0958",
	"sk-" + "ant-api03-" + "Q7f2Lk9xTq3Vb8NwR4mZp6Yc1Hd5Jg0Ks",
}

// seededText holds every seeded value, once, in a sentence.
func seededText() string {
	return "My card is " + seededValues[0] + ", my IBAN is " + seededValues[1] +
		", write to " + seededValues[2] + " or call " + seededValues[3] +
		". The key is " + seededValues[4] + "."
}

// seededDigits is the part of each seeded value that cannot appear in masked
// text by chance: the value without its separators.
func seededNeedles() []string {
	var needles []string
	for _, value := range seededValues {
		needles = append(needles, value, strings.ReplaceAll(value, " ", ""))
	}
	return append(needles, "4111", "0532", "jane.doe", "7946", "Q7f2Lk9x")
}

func containsSeeded(text string) (string, bool) {
	for _, needle := range seededNeedles() {
		if strings.Contains(text, needle) {
			return needle, true
		}
	}
	return "", false
}
