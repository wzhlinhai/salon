package dataio_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/dataio"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type testZipEntry struct {
	name     string
	method   uint16
	data     []byte
	zeroSize int64
}

func readZipEntries(t *testing.T, data []byte) []testZipEntry {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]testZipEntry, 0, len(reader.File))
	for _, file := range reader.File {
		in, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Close(); err != nil {
			t.Fatal(err)
		}
		out = append(out, testZipEntry{name: file.Name, method: file.Method, data: content})
	}
	return out
}

func writeZipEntries(t *testing.T, entries []testZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, entry := range entries {
		out, err := writer.CreateHeader(&zip.FileHeader{Name: entry.name, Method: entry.method})
		if err != nil {
			t.Fatal(err)
		}
		if entry.zeroSize > 0 {
			if _, err := io.CopyN(out, zeroReader{}, entry.zeroSize); err != nil {
				t.Fatal(err)
			}
		} else if _, err := out.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mutateZip(t *testing.T, data []byte, fn func([]testZipEntry) []testZipEntry) []byte {
	t.Helper()
	return writeZipEntries(t, fn(readZipEntries(t, data)))
}

func partData(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	for _, entry := range readZipEntries(t, data) {
		if entry.name == name {
			return entry.data
		}
	}
	t.Fatalf("zip part %s not found", name)
	return nil
}

func withParts(t *testing.T, data []byte, parts map[string][]byte) []byte {
	t.Helper()
	return mutateZip(t, data, func(entries []testZipEntry) []testZipEntry {
		seen := make(map[string]bool, len(parts))
		for i := range entries {
			if content, ok := parts[entries[i].name]; ok {
				entries[i].data = content
				seen[entries[i].name] = true
			}
		}
		for name, content := range parts {
			if !seen[name] {
				entries = append(entries, testZipEntry{name: name, method: zip.Deflate, data: content})
			}
		}
		return entries
	})
}

func withPartData(t *testing.T, data []byte, name string, content []byte) []byte {
	t.Helper()
	return withParts(t, data, map[string][]byte{name: content})
}

const emptySharedStrings = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"></sst>`

func withSharedStringsName(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	return mutateZip(t, data, func(entries []testZipEntry) []testZipEntry {
		for i := range entries {
			if strings.EqualFold(entries[i].name, "xl/sharedstrings.xml") {
				entries[i].name = name
				return entries
			}
		}
		return append(entries, testZipEntry{name: name, method: zip.Deflate, data: []byte(emptySharedStrings)})
	})
}

func addSharedStringsAlias(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	return mutateZip(t, data, func(entries []testZipEntry) []testZipEntry {
		return append(entries, testZipEntry{name: name, method: zip.Deflate, data: []byte(emptySharedStrings)})
	})
}

func (f *fixture) uploadReader(token string, body io.Reader, contentType string) upload {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodPost, dataio.UploadPath, body)
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.Handler.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			f.t.Fatalf("decode upload response %q: %v", rec.Body.String(), err)
		}
	}
	return upload{Status: rec.Code, Body: out}
}

func multipartBody(t *testing.T, data []byte, name string) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func assertFileError(t *testing.T, r upload, detail string) {
	t.Helper()
	if r.Status != http.StatusUnprocessableEntity || r.Body["detail"] != detail {
		t.Fatalf("status = %d %v, want 422 %q", r.Status, r.Body, detail)
	}
}

func partForSheet(t *testing.T, data []byte, sheet string) string {
	t.Helper()
	targets := map[string]string{}
	xmlAttrs := func(raw []byte, elem string, fn func(map[string]string)) {
		dec := xml.NewDecoder(bytes.NewReader(raw))
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			start, ok := tok.(xml.StartElement)
			if !ok || start.Name.Local != elem {
				continue
			}
			attrs := make(map[string]string, len(start.Attr))
			for _, a := range start.Attr {
				attrs[a.Name.Local] = a.Value
			}
			fn(attrs)
		}
	}
	xmlAttrs(partData(t, data, "xl/_rels/workbook.xml.rels"), "Relationship", func(a map[string]string) {
		targets[a["Id"]] = "xl/" + strings.TrimPrefix(a["Target"], "/")
	})
	var found string
	xmlAttrs(partData(t, data, "xl/workbook.xml"), "sheet", func(a map[string]string) {
		if a["name"] == sheet {
			found = targets[a["id"]]
		}
	})
	if found == "" {
		t.Fatalf("sheet %s not found", sheet)
	}
	return found
}

func xmlText(value string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(value))
	return buf.String()
}

func rawCell(ref, value string) string {
	return `<c r="` + ref + `" t="inlineStr"><is><t xml:space="preserve">` + xmlText(value) + `</t></is></c>`
}

func rawValueCell(ref, value string) string {
	return `<c r="` + ref + `"><v>` + xmlText(value) + `</v></c>`
}

func rawSharedCell(ref string, index int) string {
	return `<c r="` + ref + `" t="s"><v>` + strconv.Itoa(index) + `</v></c>`
}

func rawRow(number int, cells ...string) string {
	return `<row r="` + strconv.Itoa(number) + `">` + strings.Join(cells, "") + `</row>`
}

func rawWorksheet(rows ...string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		strings.Join(rows, "") + `</sheetData></worksheet>`)
}

func rawCustomerSheet(rows ...string) []byte {
	header := rawRow(1,
		rawCell("A1", "来源顾客ID"), rawCell("B1", "姓名"),
		rawCell("C1", "手机号(可空)"), rawCell("D1", "性别(男/女/空)"))
	return rawWorksheet(append([]string{header}, rows...)...)
}

func rawStoredSheet(rows ...string) []byte {
	header := rawRow(1,
		rawCell("A1", "来源卡号"), rawCell("B1", "来源顾客ID"), rawCell("C1", "卡种"),
		rawCell("D1", "本金"), rawCell("E1", "赠送金"), rawCell("F1", "到期日(YYYY-MM-DD,可空)"),
		rawCell("G1", "积分(整数,可空)"))
	return rawWorksheet(append([]string{header}, rows...)...)
}

func sharedStringsXML(values ...string) string {
	var buf strings.Builder
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	for _, value := range values {
		buf.WriteString(`<si><t xml:space="preserve">`)
		buf.WriteString(xmlText(value))
		buf.WriteString(`</t></si>`)
	}
	buf.WriteString(`</sst>`)
	return buf.String()
}

func TestSharedStringBombHTTP(t *testing.T) {
	f := open(t)
	const rows = 20000
	customerRows := make([]string, rows)
	for i := 1; i <= rows; i++ {
		row := i + 1
		customerRows[i-1] = rawRow(row, rawCell("A"+strconv.Itoa(row), "C"+strconv.Itoa(i)), rawSharedCell("B"+strconv.Itoa(row), 0))
	}
	data := defaultWorkbook(t)
	data = withParts(t, data, map[string][]byte{
		partForSheet(t, data, "顾客"): rawCustomerSheet(customerRows...),
		"xl/sharedStrings.xml":      []byte(sharedStringsXML(strings.Repeat("x", 200000))),
	})
	assertFileError(t, f.upload(f.Owner, data, "bomb.xlsx"), "单元格内容超过 200 字")
}

func TestSharedStringRuneLimitHTTP(t *testing.T) {
	f := open(t)
	data := defaultWorkbook(t)
	data = withParts(t, data, map[string][]byte{
		partForSheet(t, data, "顾客"): rawCustomerSheet(rawRow(2, rawCell("A2", "C1"), rawSharedCell("B2", 0), rawCell("C2", ""), rawCell("D2", ""))),
		"xl/sharedStrings.xml":      []byte(sharedStringsXML(strings.Repeat("名", 201))),
	})
	assertFileError(t, f.upload(f.Owner, data, "rune.xlsx"), "单元格内容超过 200 字")
}

func TestSharedStringsByteLimitHTTP(t *testing.T) {
	f := open(t)
	entry := `<si><t>x</t></si>`
	body := strings.Repeat(entry, dataio.MaxSharedStringsBytes/len(entry)+1)
	data := withPartData(t, defaultWorkbook(t), "xl/sharedStrings.xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`+body+`</sst>`))
	assertFileError(t, f.upload(f.Owner, data, "sst.xlsx"), "共享字符串表过大")
}

func TestWideRowLimitHTTP(t *testing.T) {
	f := open(t)
	baseRow := []string{rawCell("A2", "C1"), rawCell("B2", "顾客"), rawCell("C2", ""), rawCell("D2", "")}
	for _, tc := range []struct{ name, extra, file string }{
		{"column 21", rawCell("U2", "x"), "wide21.xlsx"},
		{"column 16384", rawCell("XFD2", "x"), "wide16384.xlsx"},
		{"formula at column 16384", `<c r="XFD2"><f>1+1</f></c>`, "formula.xlsx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := defaultWorkbook(t)
			data = withPartData(t, data, partForSheet(t, data, "顾客"), rawCustomerSheet(rawRow(2, append(append([]string(nil), baseRow...), tc.extra)...)))
			assertFileError(t, f.upload(f.Owner, data, tc.file), "工作表 顾客 第 2 行列数过多")
		})
	}
	t.Run("empty column 21 accepted", func(t *testing.T) {
		data := defaultWorkbook(t)
		data = withPartData(t, data, partForSheet(t, data, "顾客"), rawCustomerSheet(rawRow(2, baseRow...)+`<c r="U2"/>`))
		if r := f.upload(f.Owner, data, "empty21.xlsx"); r.Status != http.StatusOK {
			t.Fatalf("empty column 21 = %d %v", r.Status, r.Body)
		}
	})
}

func TestInlineAndValueLengthHTTP(t *testing.T) {
	f := open(t)
	for _, tc := range []struct {
		name, sheet, file, detail string
		xml                       []byte
	}{
		{"inline string", "顾客", "inline.xlsx", "工作表 顾客 第 2 行单元格内容超过 200 字", rawCustomerSheet(
			rawRow(2, rawCell("A2", "C1"), rawCell("B2", strings.Repeat("名", 201)), rawCell("C2", ""), rawCell("D2", "")),
		)},
		{"cached value", "储值卡", "value.xlsx", "工作表 储值卡 第 2 行单元格内容超过 200 字", rawStoredSheet(
			rawRow(2, rawCell("A2", "K1"), rawCell("B2", "C1"), rawCell("C2", "储值卡A"), rawValueCell("D2", strings.Repeat("9", 201)), rawCell("E2", "0"), rawCell("F2", ""), rawCell("G2", "")),
		)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := defaultWorkbook(t)
			data = withPartData(t, data, partForSheet(t, data, tc.sheet), tc.xml)
			assertFileError(t, f.upload(f.Owner, data, tc.file), tc.detail)
		})
	}
}

func TestExtraColumnBeyondHeaderHTTP(t *testing.T) {
	f := open(t)
	data := workbook(t,
		sheetWith(customerHeader, []string{"C1", "顾客", "", "", "多余"}),
		sheetWith(storedHeader), sheetWith(countHeader),
		sheetWith(summaryHeader, []string{"1", "0", "0", "0", "0"}),
	)
	assertFileError(t, f.upload(f.Owner, data, "extra.xlsx"), "工作表 顾客 第 2 行超出表头列数")
}

type limitCase struct {
	sheet string
	field string
	value string
	limit int
}

func limitWorkbook(t *testing.T, item limitCase) []byte {
	t.Helper()
	sheets := map[string][][]string{
		"顾客":   sheetWith(customerHeader, []string{"C1", "顾客", "", ""}),
		"储值卡":  sheetWith(storedHeader, []string{"K1", "C1", "储值卡A", "10", "0", "", ""}),
		"次卡套餐": sheetWith(countHeader, []string{"K2", "C1", "剪发十次", "剪发", "1", "0", ""}),
		"汇总":   sheetWith(summaryHeader, []string{"1", "0", "0", "0", "0"}),
	}
	if s := sheets[item.sheet]; s != nil {
		for i, header := range s[0] {
			if header == item.field {
				s[1][i] = item.value
			}
		}
	}
	return workbook(t, sheets["顾客"], sheets["储值卡"], sheets["次卡套餐"], sheets["汇总"])
}

func TestCellLengthLimits(t *testing.T) {
	f := open(t)
	zeroAmount := "00000000000000000.00"
	zeroCount := strings.Repeat("0", 20)
	cases := []limitCase{
		{"顾客", "来源顾客ID", "", 64},
		{"顾客", "姓名", "", 40},
		{"顾客", "手机号(可空)", "", 20},
		{"顾客", "性别(男/女/空)", "", 2},
		{"储值卡", "来源卡号", "", 64},
		{"储值卡", "来源顾客ID", "", 64},
		{"储值卡", "卡种", "", 40},
		{"储值卡", "本金", "", 20},
		{"储值卡", "赠送金", "", 20},
		{"储值卡", "到期日(YYYY-MM-DD,可空)", "", 20},
		{"储值卡", "积分(整数,可空)", "", 20},
		{"次卡套餐", "来源卡号", "", 64},
		{"次卡套餐", "来源顾客ID", "", 64},
		{"次卡套餐", "卡种", "", 40},
		{"次卡套餐", "项目", "", 40},
		{"次卡套餐", "剩余购买次数", "", 20},
		{"次卡套餐", "剩余赠送次数", "", 20},
		{"次卡套餐", "到期日(可空)", "", 20},
		{"汇总", "顾客数", "", 20},
		{"汇总", "储值卡数", "", 20},
		{"汇总", "本金合计", "", 20},
		{"汇总", "赠送金合计", "", 20},
		{"汇总", "次卡套餐卡数", "", 20},
	}
	for _, item := range cases {
		t.Run(item.sheet+"/"+item.field, func(t *testing.T) {
			over := limitWorkbook(t, limitCase{sheet: item.sheet, field: item.field, value: strings.Repeat("超", item.limit+1), limit: item.limit})
			assertFileError(t, f.upload(f.Owner, over, "limit.xlsx"), fmt.Sprintf("工作表 %s 第 2 行「%s」超过 %d 字", item.sheet, item.field, item.limit))

			atLimit := strings.Repeat("a", item.limit)
			switch item.field {
			case "本金", "赠送金", "本金合计", "赠送金合计":
				atLimit = zeroAmount
			case "积分(整数,可空)", "剩余购买次数", "剩余赠送次数", "顾客数", "储值卡数", "次卡套餐卡数":
				atLimit = zeroCount
			case "到期日(YYYY-MM-DD,可空)", "到期日(可空)":
				atLimit = strings.Repeat("2", item.limit)
			case "性别(男/女/空)":
				atLimit = strings.Repeat("男", item.limit)
			}
			ok := limitWorkbook(t, limitCase{sheet: item.sheet, field: item.field, value: atLimit, limit: item.limit})
			r := f.upload(f.Owner, ok, "at-limit.xlsx")
			if item.sheet == "汇总" && (item.field == "本金合计" || item.field == "赠送金合计") {
				if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Body["detail"].(string), "格式不正确") {
					t.Fatalf("at limit rejected by length: %d %v", r.Status, r.Body)
				}
				return
			}
			if r.Status != http.StatusOK {
				t.Fatalf("at limit = %d %v", r.Status, r.Body)
			}
		})
	}
}

type blockingReader struct {
	data    []byte
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	<-r.release
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestPreviewConcurrency(t *testing.T) {
	f := open(t)
	_, managerToken := f.Hire("店长", "002", "manager", f.Role("店长"))
	firstBody, firstType := multipartBody(t, defaultWorkbook(t), "first.xlsx")
	reader := &blockingReader{data: firstBody, started: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(reader.release) }) }
	defer release()
	firstDone := make(chan upload, 1)
	go func() { firstDone <- f.uploadReader(f.Owner, reader, firstType) }()
	<-reader.started

	waitUpload := func(token, name string, timeout time.Duration) upload {
		body, ct := multipartBody(t, defaultWorkbook(t), name)
		done := make(chan upload, 1)
		go func() { done <- f.uploadReader(token, bytes.NewReader(body), ct) }()
		select {
		case r := <-done:
			return r
		case <-time.After(timeout):
			t.Fatalf("%s timed out", name)
			return upload{}
		}
	}
	if second := waitUpload(f.Owner, "second.xlsx", 5*time.Second); second.Status != http.StatusTooManyRequests || second.Body["detail"] != "正在处理其他导入，请稍后再试" {
		t.Fatalf("busy = %d %v", second.Status, second.Body)
	}
	if forbidden := waitUpload(managerToken, "forbidden.xlsx", 5*time.Second); forbidden.Status != http.StatusForbidden || forbidden.Body["detail"] != "permission denied" {
		t.Fatalf("forbidden = %d %v", forbidden.Status, forbidden.Body)
	}

	release()
	select {
	case first := <-firstDone:
		if first.Status != http.StatusOK {
			t.Fatalf("first preview = %d %v", first.Status, first.Body)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("first preview did not finish after release")
	}
	if third := f.upload(f.Owner, defaultWorkbook(t), "third.xlsx"); third.Status != http.StatusOK {
		t.Fatalf("after release = %d %v", third.Status, third.Body)
	}
}

func TestCanonicalEntryNames(t *testing.T) {
	f := open(t)
	t.Run("backslash shared strings", func(t *testing.T) {
		assertFileError(t, f.upload(f.Owner, withSharedStringsName(t, defaultWorkbook(t), `xl\sharedStrings.xml`), "alias.xlsx"), "Excel 文件结构不受支持")
	})
	t.Run("duplicate lowercase", func(t *testing.T) {
		assertFileError(t, f.upload(f.Owner, addSharedStringsAlias(t, defaultWorkbook(t), "XL/SharedStrings.XML"), "duplicate.xlsx"), "Excel 文件结构不受支持")
	})
	t.Run("backslash worksheet", func(t *testing.T) {
		data := defaultWorkbook(t)
		part := partForSheet(t, data, "顾客")
		data = mutateZip(t, data, func(entries []testZipEntry) []testZipEntry {
			for i := range entries {
				if entries[i].name == part {
					entries[i].name = strings.ReplaceAll(part, "/", `\`)
				}
			}
			return entries
		})
		assertFileError(t, f.upload(f.Owner, data, "sheet-alias.xlsx"), "Excel 文件结构不受支持")
	})
}

func TestSharedStringAliasNames(t *testing.T) {
	f := open(t)
	for _, name := range []string{"xl/sharedstrings.xml", "XL/SharedStrings.XML"} {
		t.Run(name, func(t *testing.T) {
			assertFileError(t, f.upload(f.Owner, withSharedStringsName(t, defaultWorkbook(t), name), "sst-alias.xlsx"), "Excel 文件结构不受支持")
		})
	}
}

func TestRootRelationshipTarget(t *testing.T) {
	f := open(t)
	data := defaultWorkbook(t)
	original := partData(t, data, "_rels/.rels")
	rels := bytes.Replace(original, []byte(`Target="xl/workbook.xml"`), []byte(`Target="xl/workbook2.xml"`), 1)
	if bytes.Equal(original, rels) {
		t.Fatal("root officeDocument target not found")
	}
	data = withParts(t, data, map[string][]byte{
		"xl/workbook2.xml":            partData(t, data, "xl/workbook.xml"),
		"xl/_rels/workbook2.xml.rels": partData(t, data, "xl/_rels/workbook.xml.rels"),
		"_rels/.rels":                 rels,
	})
	assertFileError(t, f.upload(f.Owner, data, "root-target.xlsx"), "Excel 文件结构不受支持")
}

func TestWorksheetTargetOutside(t *testing.T) {
	f := open(t)
	for _, tc := range []struct {
		name, target, copyTo, file string
	}{
		{"outside prefix with existing part", "/xl/evil/sheet1.xml", "xl/evil/sheet1.xml", "outside.xlsx"},
		{"missing target", "/xl/worksheets/missing.xml", "", "missing-target.xlsx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := defaultWorkbook(t)
			part := partForSheet(t, data, "顾客")
			original := partData(t, data, "xl/_rels/workbook.xml.rels")
			rels := bytes.Replace(original, []byte(`Target="`+strings.TrimPrefix(part, "xl/")+`"`), []byte(`Target="`+tc.target+`"`), 1)
			if bytes.Equal(original, rels) {
				t.Fatal("customer worksheet relationship not found")
			}
			updates := map[string][]byte{"xl/_rels/workbook.xml.rels": rels}
			if tc.copyTo != "" {
				updates[tc.copyTo] = partData(t, data, part)
			}
			assertFileError(t, f.upload(f.Owner, withParts(t, data, updates), tc.file), "Excel 文件结构不受支持")
		})
	}
}

func TestDuplicateBusinessSheet(t *testing.T) {
	f := open(t)
	data := defaultWorkbook(t)
	wb := partData(t, data, "xl/workbook.xml")
	loc := regexp.MustCompile(`<sheet[^>]*name="顾客"[^>]*></sheet>`).FindIndex(wb)
	if loc == nil {
		t.Fatal("customer sheet element not found")
	}
	modified := append(append(append([]byte{}, wb[:loc[1]]...), wb[loc[0]:loc[1]]...), wb[loc[1]:]...)
	assertFileError(t, f.upload(f.Owner, withPartData(t, data, "xl/workbook.xml", modified), "duplicate-sheet.xlsx"), "Excel 文件结构不受支持")
}

func TestAbsoluteCellRefs(t *testing.T) {
	f := open(t)
	for _, ref := range []string{"$U$2", "$XFD$2", "ZZZZZZZZZZZZZZZZZZZZ2"} {
		t.Run(ref, func(t *testing.T) {
			data := defaultWorkbook(t)
			data = withPartData(t, data, partForSheet(t, data, "顾客"), rawCustomerSheet(
				rawRow(2, rawCell("A2", "C1"), rawCell("B2", "顾客"), rawCell("C2", ""), rawCell("D2", ""), `<c r="`+ref+`"><v>1</v></c>`),
			))
			assertFileError(t, f.upload(f.Owner, data, "absolute.xlsx"), "工作表 顾客 第 2 行列数过多")
		})
	}
}

func TestCellsWithoutRef(t *testing.T) {
	f := open(t)
	cells := make([]string, 21)
	for i := range cells {
		cells[i] = `<c><v>1</v></c>`
	}
	data := defaultWorkbook(t)
	data = withPartData(t, data, partForSheet(t, data, "顾客"), rawCustomerSheet(rawRow(2, cells...)))
	assertFileError(t, f.upload(f.Owner, data, "no-ref.xlsx"), "工作表 顾客 第 2 行列数过多")
}

func TestWhitespaceCellContent(t *testing.T) {
	f := open(t)
	for _, tc := range []struct {
		name, row, file, detail string
	}{
		{"whitespace cached value at column 21", rawRow(2, rawCell("A2", "C1"), rawCell("B2", "顾客"), rawCell("C2", ""), rawCell("D2", ""), `<c r="U2"><v> </v></c>`), "space.xlsx", "工作表 顾客 第 2 行列数过多"},
		{"padded inline string", rawRow(2, rawCell("A2", "C1"), rawCell("B2", strings.Repeat(" ", 201)+"X"), rawCell("C2", ""), rawCell("D2", "")), "padded.xlsx", "工作表 顾客 第 2 行单元格内容超过 200 字"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := defaultWorkbook(t)
			data = withPartData(t, data, partForSheet(t, data, "顾客"), rawCustomerSheet(tc.row))
			assertFileError(t, f.upload(f.Owner, data, tc.file), tc.detail)
		})
	}
}

func TestExtraSheetIgnored(t *testing.T) {
	f := open(t)
	data := defaultWorkbook(t)
	data = withParts(t, data, map[string][]byte{
		"xl/worksheets/sheet99.xml": rawWorksheet(rawRow(1, rawCell("AD1", strings.Repeat("说", 300)))),
		"xl/workbook.xml":           bytes.Replace(partData(t, data, "xl/workbook.xml"), []byte(`</sheets>`), []byte(`<sheet name="说明" sheetId="99" r:id="rId99"/></sheets>`), 1),
		"xl/_rels/workbook.xml.rels": bytes.Replace(partData(t, data, "xl/_rels/workbook.xml.rels"), []byte(`</Relationships>`),
			[]byte(`<Relationship Id="rId99" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet99.xml"/></Relationships>`), 1),
	})
	if r := f.upload(f.Owner, data, "extra-sheet.xlsx"); r.Status != http.StatusOK {
		t.Fatalf("extra sheet = %d %v", r.Status, r.Body)
	}
}

func TestSSTPhoneticRunIgnored(t *testing.T) {
	f := open(t)
	data := defaultWorkbook(t)
	sst := []byte(emptySharedStrings)
	for _, entry := range readZipEntries(t, data) {
		if entry.name == "xl/sharedStrings.xml" {
			sst = entry.data
			break
		}
	}
	si := `<si><t>短</t><rPh sb="0" eb="1"><t>` + strings.Repeat("音", 300) + `</t></rPh></si>`
	data = withPartData(t, data, "xl/sharedStrings.xml", bytes.Replace(sst, []byte(`</sst>`), []byte(si+`</sst>`), 1))
	if r := f.upload(f.Owner, data, "phonetic.xlsx"); r.Status != http.StatusOK {
		t.Fatalf("phonetic run = %d %v", r.Status, r.Body)
	}
}

func addOversizedXMLComment(t *testing.T, content []byte, closing string, size int) []byte {
	t.Helper()
	if !bytes.Contains(content, []byte(closing)) {
		t.Fatalf("XML part lacks closing tag %q", closing)
	}
	return bytes.Replace(content, []byte(closing), []byte("<!--"+strings.Repeat("x", size)+"-->"+closing), 1)
}

func TestPrescanRejectsOversizedDecompressedPartsHTTP(t *testing.T) {
	f := open(t)
	base := defaultWorkbook(t)
	customerPart := partForSheet(t, base, "顾客")
	for _, tc := range []struct{ name, part, closing string }{
		{"root relationships", "_rels/.rels", "</Relationships>"},
		{"workbook", "xl/workbook.xml", "</workbook>"},
		{"workbook relationships", "xl/_rels/workbook.xml.rels", "</Relationships>"},
		{"business worksheet", customerPart, "</worksheet>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := addOversizedXMLComment(t, partData(t, base, tc.part), tc.closing, dataio.MaxUnzipBytes+1)
			assertFileError(t, f.upload(f.Owner, withPartData(t, base, tc.part, content), "oversized.xlsx"), "Excel 文件解压后过大")
		})
	}
}

// 单个部件都不超过总上限，但两个部件合计超过时，共享预算仍然拒绝。
func TestPrescanSharedDecompressionBudget(t *testing.T) {
	f := open(t)
	base := defaultWorkbook(t)
	size := dataio.MaxUnzipBytes/2 + 1
	data := withParts(t, base, map[string][]byte{
		"_rels/.rels":     addOversizedXMLComment(t, partData(t, base, "_rels/.rels"), "</Relationships>", size),
		"xl/workbook.xml": addOversizedXMLComment(t, partData(t, base, "xl/workbook.xml"), "</workbook>", size),
	})
	assertFileError(t, f.upload(f.Owner, data, "shared-budget.xlsx"), "Excel 文件解压后过大")
}
