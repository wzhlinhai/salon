package aiconversations

import (
	"bytes"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"
)

const (
	// maxFileTextRunes 是一个文件最多转出多少字。
	maxFileTextRunes = 16000
	// Excel 解压后的大小上限，防止很小的文件解出很大的内容。
	maxUnzipBytes    = 64 << 20
	maxUnzipXMLBytes = 16 << 20

	fileTooLarge = "文件超过 5 MB"
)

// excelSlots 限制同时解析几个 Excel：解析占内存，超出的排队。
var excelSlots = make(chan struct{}, 2)

// fileText 把文件转成给模型读的文字：Excel 按工作表逐行、格子之间用制表符；CSV 和文本原样，国标编码的先转成 UTF-8。
// 太长时只留前 maxFileTextRunes 字，truncated 为 true。
func fileText(filename string, data []byte) (text string, truncated bool, err error) {
	switch strings.ToLower(path.Ext(filename)) {
	case ".xlsx", ".xlsm":
		text, err = excelText(data)
	case ".csv", ".tsv", ".txt", ".md":
		text, err = plainText(data)
	case ".xls":
		return "", false, badAttachment("旧格式的 Excel（.xls）读不了，请另存为 .xlsx 再发")
	default:
		return "", false, badAttachment("只能发图片（JPG、PNG、WebP）、Excel（.xlsx）、CSV 和文本文件")
	}
	if err != nil {
		return "", false, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false, badAttachment("文件是空的")
	}
	kept := truncateRunes(text, maxFileTextRunes)
	return kept, len(kept) < len(text), nil
}

func plainText(data []byte) (string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
		if err != nil {
			return "", badAttachment("读不出文件里的文字")
		}
		data = decoded
	}
	// 数据库存不了 NUL；带 NUL 或解不出的字符，说明它不是文本。
	if bytes.IndexByte(data, 0) >= 0 || bytes.ContainsRune(data, utf8.RuneError) {
		return "", badAttachment("读不出文件里的文字")
	}
	return string(data), nil
}

func excelText(data []byte) (string, error) {
	excelSlots <- struct{}{}
	defer func() { <-excelSlots }()
	unreadable := badAttachment("读不出这份 Excel，请确认文件没有损坏、没有加密码")
	book, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{UnzipSizeLimit: maxUnzipBytes, UnzipXMLSizeLimit: maxUnzipXMLBytes})
	if err != nil {
		return "", unreadable
	}
	defer func() { _ = book.Close() }()
	var out strings.Builder
	left := maxFileTextRunes
	for _, sheet := range book.GetSheetList() {
		rows, err := book.Rows(sheet)
		if err != nil {
			// 图表页等没有格子的工作表。
			continue
		}
		named := false
		for rows.Next() && left > 0 {
			cells, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return "", unreadable
			}
			line := strings.TrimRight(strings.Join(cells, "\t"), "\t ")
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !named {
				named = true
				out.WriteString("工作表「" + sheet + "」：\n")
			}
			line = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(line)
			out.WriteString(line + "\n")
			left -= utf8.RuneCountInString(line) + 1
		}
		_ = rows.Close()
	}
	return out.String(), nil
}
