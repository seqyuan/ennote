package artifacts

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

// rewriteXLSXEntry returns a copy of the workbook with one zip entry replaced.
// The container stays policy-valid (entry count, ratio, expanded size), so the
// payload exercises excelize's semantic parsing, not validateXLSXArchive.
func rewriteXLSXEntry(t *testing.T, data []byte, name string, content []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	replaced := false
	for _, entry := range reader.File {
		rc, err := entry.Open()
		require.NoError(t, err)
		body, err := io.ReadAll(rc)
		require.NoError(t, err)
		_ = rc.Close()
		if entry.Name == name {
			body = content
			replaced = true
		}
		w, err := writer.Create(entry.Name)
		require.NoError(t, err)
		_, err = w.Write(body)
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.True(t, replaced, "entry %s not found in workbook", name)
	return out.Bytes()
}

func newTestWorkbook(t *testing.T) []byte {
	t.Helper()
	book := excelize.NewFile()
	defer func() { _ = book.Close() }()
	sheet := book.GetSheetName(0)
	require.NoError(t, book.SetCellValue(sheet, "A1", "gene"))
	require.NoError(t, book.SetCellValue(sheet, "B1", "value"))
	require.NoError(t, book.SetCellValue(sheet, "A2", "BRCA1"))
	require.NoError(t, book.SetCellValue(sheet, "B2", 7))
	var encoded bytes.Buffer
	require.NoError(t, book.Write(&encoded))
	return encoded.Bytes()
}

// parseXLSXBounded runs parseXLSXPreview with a panic guard and a bounded
// timeout. A hang or a panic is a failure regardless of which side of the
// excelize fix produced it.
func parseXLSXBounded(t *testing.T, data []byte) (preview TablePreview, err error, panicked bool) {
	t.Helper()
	type result struct {
		preview  TablePreview
		err      error
		panicked bool
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- result{panicked: true}
			}
		}()
		p, e := parseXLSXPreview(data, "", DefaultPreviewRows, DefaultPreviewColumns)
		done <- result{preview: p, err: e}
	}()
	select {
	case r := <-done:
		return r.preview, r.err, r.panicked
	case <-time.After(10 * time.Second):
		t.Fatal("parseXLSXPreview did not return within 10s on a hostile workbook")
		return TablePreview{}, nil, false
	}
}

// TestXLSXPreviewRejectsUnboundedRowNumber pins GO-2026-6685: a small sheet
// XML claiming an astronomically large row number must not drive unbounded
// allocation in Rows.Columns. validateXLSXArchive cannot catch this (the
// container is tiny and well-formed); the defense is excelize's row bound.
func TestXLSXPreviewRejectsUnboundedRowNumber(t *testing.T) {
	data := newTestWorkbook(t)
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	var sheetXML []byte
	for _, entry := range reader.File {
		if entry.Name == "xl/worksheets/sheet1.xml" {
			rc, err := entry.Open()
			require.NoError(t, err)
			sheetXML, err = io.ReadAll(rc)
			require.NoError(t, err)
			_ = rc.Close()
		}
	}
	require.NotEmpty(t, sheetXML)
	hostile := strings.ReplaceAll(string(sheetXML), `r="A2"`, `r="A999999999"`)
	hostile = strings.ReplaceAll(hostile, `r="B2"`, `r="B999999999"`)
	hostile = strings.ReplaceAll(hostile, `<row r="2"`, `<row r="999999999"`)
	require.NotEqual(t, string(sheetXML), hostile, "row rewrite did not apply")
	data = rewriteXLSXEntry(t, data, "xl/worksheets/sheet1.xml", []byte(hostile))
	require.NoError(t, validateXLSXArchive(data)) // container policy passes; semantics must defend

	_, err, panicked := parseXLSXBounded(t, data)
	assert.False(t, panicked, "unbounded row number must not panic")
	assert.Error(t, err, "row number beyond the sheet limit must be rejected, not honored")
}

// TestXLSXPreviewRejectsNegativeSharedStringIndex pins GO-2026-6452: a cell
// referencing shared string -1 used to panic inside Rows.Columns. The fixed
// parser degrades the invalid reference to an empty cell (observed behavior
// of v2.11.1) instead of panicking; the rest of the sheet stays intact.
func TestXLSXPreviewRejectsNegativeSharedStringIndex(t *testing.T) {
	data := newTestWorkbook(t) // string cells force a sharedStrings.xml
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	var sheetXML []byte
	for _, entry := range reader.File {
		if entry.Name == "xl/worksheets/sheet1.xml" {
			rc, err := entry.Open()
			require.NoError(t, err)
			sheetXML, err = io.ReadAll(rc)
			require.NoError(t, err)
			_ = rc.Close()
		}
	}
	require.NotEmpty(t, sheetXML)
	require.Contains(t, string(sheetXML), `t="s"`)
	hostile := strings.Replace(string(sheetXML), `<v>0</v>`, `<v>-1</v>`, 1)
	require.NotEqual(t, string(sheetXML), hostile)
	data = rewriteXLSXEntry(t, data, "xl/worksheets/sheet1.xml", []byte(hostile))
	require.NoError(t, validateXLSXArchive(data))

	preview, err, panicked := parseXLSXBounded(t, data)
	assert.False(t, panicked, "negative shared-string index must not panic")
	require.NoError(t, err)
	require.NotEmpty(t, preview.Columns)
	assert.Equal(t, "", preview.Columns[0], "invalid shared-string reference must degrade to an empty cell")
	assert.Equal(t, "value", preview.Columns[1], "unrelated cells must survive")
}
