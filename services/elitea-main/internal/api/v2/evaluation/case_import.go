package evaluation

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Import of dataset cases from a CSV or JSON file (issue 4138).
//
// The SERVER parses the file: the limits, the encoding check and the row
// numbers in the messages are then the same for every client. The parse is
// all or nothing, and so is the write (DatasetRepository.ImportCases): one bad
// row, or one row too many, stores no case.
//
// Every row becomes a CaseWriteInput and passes the same Normalize and
// Validate as a case typed by hand.

// MaxImportFileBytes bounds one import file. Ten cases with the longest input
// and expected answer are 640 KiB of text; the rest is quoting and escaping.
const MaxImportFileBytes = 1 << 20 // 1 MiB

const (
	importColumnInput    = "input"
	importColumnExpected = "expected_output"
)

var utf8ByteOrderMark = []byte{0xEF, 0xBB, 0xBF}

// ParseCaseImport reads the cases of one import file. The file name's
// extension selects the format.
func ParseCaseImport(filename string, content []byte) ([]CaseWriteInput, error) {
	var parse func([]byte) ([]CaseWriteInput, error)
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".csv":
		parse = parseCSVCases
	case ".json":
		parse = parseJSONCases
	default:
		return nil, apierr.BadRequest("unsupported file type: select a .csv or .json file")
	}
	content = bytes.TrimPrefix(content, utf8ByteOrderMark)
	if !utf8.Valid(content) {
		return nil, apierr.BadRequest("the file is not UTF-8 text: save it with the UTF-8 encoding and import it again")
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return nil, apierr.BadRequest("the file is empty")
	}
	return parse(content)
}

// parseCSVCases reads a header row and one case per record. Row numbers count
// the records after the header, and the line is the line of the file.
func parseCSVCases(content []byte) ([]CaseWriteInput, error) {
	reader := csv.NewReader(bytes.NewReader(content))
	// The column count is checked below, where the message can name the row.
	reader.FieldsPerRecord = -1

	header, err := reader.Read()
	if err != nil {
		return nil, csvSyntaxError(err)
	}
	columns, err := importColumns(header)
	if err != nil {
		return nil, err
	}

	type record struct {
		row, line int
		cells     []string
	}
	var records []record
	filled := 0
	for row := 1; ; row++ {
		cells, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, csvSyntaxError(err)
		}
		// A spreadsheet often writes rows of empty cells after the data.
		if blankCells(cells) {
			continue
		}
		filled++
		// Past the cap the rows are only counted, for the message.
		if filled <= MaxCasesPerDataset {
			line, _ := reader.FieldPos(0)
			records = append(records, record{row: row, line: line, cells: cells})
		}
	}
	if err := checkImportRowCount(filled); err != nil {
		return nil, err
	}

	cases := make([]CaseWriteInput, 0, len(records))
	for _, rec := range records {
		where := fmt.Sprintf("row %d (line %d)", rec.row, rec.line)
		if len(rec.cells) != len(header) {
			return nil, apierr.BadRequest(fmt.Sprintf("%s has %d cells and the header has %d: put quotes around text that contains a comma",
				where, len(rec.cells), len(header)))
		}
		var item CaseWriteInput
		for index, cell := range rec.cells {
			switch columns[index] {
			case importColumnInput:
				item.Input = cell
			case importColumnExpected:
				item.ExpectedOutput = &cell
			default:
				if strings.TrimSpace(cell) != "" {
					return nil, apierr.BadRequest(fmt.Sprintf("%s has text in column %d, which has no name in the header", where, index+1))
				}
			}
		}
		if err := finishImportedCase(&item, where); err != nil {
			return nil, err
		}
		cases = append(cases, item)
	}
	return cases, nil
}

// importColumns reads the header: the known column name of each position, or
// "" for a column with no name. An unknown column is refused, not dropped, as
// an unknown field of a typed case is.
func importColumns(header []string) ([]string, error) {
	columns := make([]string, len(header))
	seen := map[string]bool{}
	for index, cell := range header {
		name := strings.ToLower(strings.TrimSpace(cell))
		switch name {
		case "":
			continue
		case importColumnInput, importColumnExpected:
		default:
			if !seen[importColumnInput] && index == 0 {
				return nil, apierr.BadRequest(`the first row must name the columns: "input" and, if you have expected answers, "expected_output", separated by commas`)
			}
			return nil, apierr.BadRequest(fmt.Sprintf("unknown column %q: the file can have the columns input and expected_output", clipForMessage(name)))
		}
		if seen[name] {
			return nil, apierr.BadRequest(fmt.Sprintf("the column %q appears more than once", name))
		}
		seen[name] = true
		columns[index] = name
	}
	if !seen[importColumnInput] {
		return nil, apierr.BadRequest(`the column "input" is missing: the first row must name the columns`)
	}
	return columns, nil
}

func blankCells(cells []string) bool {
	for _, cell := range cells {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func csvSyntaxError(err error) error {
	var parse *csv.ParseError
	if errors.As(err, &parse) {
		reason := "it is not valid CSV"
		switch {
		case errors.Is(parse.Err, csv.ErrQuote):
			reason = "a quoted cell is not closed, or has text after its closing quote"
		case errors.Is(parse.Err, csv.ErrBareQuote):
			reason = `a quote is inside an unquoted cell: put the cell in quotes and write the quote as ""`
		}
		return apierr.BadRequest(fmt.Sprintf("the file cannot be read at line %d: %s", parse.StartLine, reason))
	}
	return apierr.BadRequest("the file cannot be read as CSV")
}

// parseJSONCases reads an array of case objects. Each object has the fields
// of a typed case; an unknown field is refused.
func parseJSONCases(content []byte) ([]CaseWriteInput, error) {
	if !json.Valid(content) {
		var syntax *json.SyntaxError
		var ignored json.RawMessage
		if errors.As(json.Unmarshal(content, &ignored), &syntax) {
			end := min(int(syntax.Offset), len(content))
			return nil, apierr.BadRequest(fmt.Sprintf("the file is not valid JSON: error at line %d",
				1+bytes.Count(content[:end], []byte("\n"))))
		}
		return nil, apierr.BadRequest("the file is not valid JSON")
	}
	if bytes.TrimSpace(content)[0] != '[' {
		return nil, apierr.BadRequest(`the file must hold a JSON array of cases: [{"input": "...", "expected_output": "..."}]`)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(content, &rows); err != nil {
		return nil, apierr.BadRequest("the file is not valid JSON")
	}
	if err := checkImportRowCount(len(rows)); err != nil {
		return nil, err
	}

	cases := make([]CaseWriteInput, 0, len(rows))
	for index, raw := range rows {
		where := fmt.Sprintf("row %d", index+1)
		if raw[0] != '{' {
			return nil, apierr.BadRequest(where + ` is not an object: each case is {"input": "...", "expected_output": "..."}`)
		}
		var item CaseWriteInput
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&item); err != nil {
			var wrongType *json.UnmarshalTypeError
			if errors.As(err, &wrongType) && wrongType.Field != "" {
				want := "text"
				switch wrongType.Type.Kind() {
				case reflect.Map:
					want = "an object"
				case reflect.Bool, reflect.Pointer:
					want = "true or false"
				}
				return nil, apierr.BadRequest(fmt.Sprintf("%s: %s must be %s", where, wrongType.Field, want))
			}
			return nil, apierr.BadRequest(where + ": " + strings.TrimPrefix(err.Error(), "json: "))
		}
		if err := finishImportedCase(&item, where); err != nil {
			return nil, err
		}
		cases = append(cases, item)
	}
	return cases, nil
}

// checkImportRowCount refuses a file that no dataset can take. The room left
// in THIS dataset is checked by the write, under the dataset's lock.
func checkImportRowCount(count int) error {
	if count == 0 {
		return apierr.BadRequest("the file has no cases")
	}
	if count > MaxCasesPerDataset {
		return apierr.Conflict(fmt.Sprintf("the file has %d cases and a dataset holds at most %d: no case was imported", count, MaxCasesPerDataset))
	}
	return nil
}

// finishImportedCase applies the rules of a typed case and names the row in a
// refusal. An empty expected answer in a file means "none stated": stored as
// an empty string it would tell the judge to fail every answer.
func finishImportedCase(item *CaseWriteInput, where string) error {
	item.Normalize()
	if item.ExpectedOutput != nil && *item.ExpectedOutput == "" {
		item.ExpectedOutput = nil
	}
	if err := item.Validate(); err != nil {
		var refused *apierr.APIError
		if errors.As(err, &refused) {
			return &apierr.APIError{Status: refused.Status, Code: refused.Code, Message: where + ": " + refused.Message}
		}
		return err
	}
	return nil
}

// clipForMessage bounds file text that a message quotes.
func clipForMessage(text string) string {
	const limit = 60
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return text
}
