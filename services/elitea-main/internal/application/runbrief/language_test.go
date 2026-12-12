package runbrief

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLanguageMismatchFindsTheReportedBriefs(t *testing.T) {
	for name, tc := range map[string]struct{ request, goal string }{
		"say hello":   {"Say hello.", "Decir hola."},
		"say goodbye": {"Say goodbye.", "Decir adiós."},
		"french": {"Translate the word cat into French.",
			"Traduire le mot « cat » en français."},
		"poem": {"Remember my code word: QA5-LYNX-121014221. Write an eight-line poem about a lighthouse, " +
			"then end with a line that is exactly: Ref: QA5-RB-121014",
			"Escribir un poema de ocho líneas sobre un faro y terminar con una línea exacta de referencia, " +
				"recordando el código indicado."},
		"russian request, english brief": {"Скажи привет.", "Say hello to the person."},
		"english request, russian brief": {"Say hello.", "Поприветствовать пользователя."},
	} {
		t.Run(name, func(t *testing.T) {
			require.True(t, LanguageMismatch(tc.request, Brief{Goal: tc.goal}))
		})
	}
}

func TestLanguageMismatchKeepsMatchingShortAndMixedBriefs(t *testing.T) {
	for name, tc := range map[string]struct{ request, goal string }{
		"english":          {"Say hello.", "Say hello to the person."},
		"russian":          {"Скажи привет.", "Поприветствовать пользователя."},
		"spanish":          {"Escribir un poema sobre el mar.", "Escribir un poema sobre el mar."},
		"code word only":   {"QA5-LYNX", "Recordar QA5-LYNX."},
		"no listed words":  {"Add a CSV export", "Ship the export"},
		"one letter":       {"r", "Decir hola."},
		"english about fr": {"Translate the word cat into French.", "Translate the word cat into French."},
		"quoted spanish":   {"Translate 'hola' into English.", "Give the English word for 'hola'."},
		"japanese both":    {"こんにちはと言って", "挨拶する"},
		// Review of #3606: short tokens of technical English never name
		// another language, and a repeated word counts once.
		"variables": {"plot x vs y, then set the y axis", "Plot x against y and set the y axis."},
		"al and y":  {"Compare series y with series y2 and label al the points", "Compare the two series and label the points."},
		"tokens": {"Run uno, dos and con; check est, pas, den and mot in the logs.",
			"Run the commands and check the logs for the listed tokens."},
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, LanguageMismatch(tc.request, Brief{Goal: tc.goal}))
		})
	}
}

func TestLanguageMismatchReadsEveryBriefField(t *testing.T) {
	brief := Brief{
		Goal:        "QA5-LYNX",
		DoneWhen:    []Condition{{ID: "c1", Text: "El poema tiene ocho líneas."}},
		Constraints: []string{"Terminar con una línea exacta."},
	}
	require.True(t, LanguageMismatch("Write an eight-line poem about the sea, then stop.", brief))
}
