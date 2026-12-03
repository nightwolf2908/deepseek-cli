package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

func (a *workspaceAgent) createPDF(ctx context.Context, path, text string) (string, error) {
	if !projectPath(path) || !strings.EqualFold(filepath.Ext(path), ".pdf") {
		return "", errors.New("provide a project-relative .pdf path")
	}
	if err := a.checkPath(filepath.Dir(path)); err != nil {
		return "", err
	}
	if _, err := a.root.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return "", err
		}
		return "", errors.New("the PDF path already exists; choose a new filename")
	}
	document, err := plainTextPDF(text)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	temp, err := a.stageFile(path, document, 0644)
	if err != nil {
		return "", err
	}
	defer a.root.Remove(temp)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := a.root.Link(temp, path); err != nil {
		return "", err
	}
	return "Created PDF: " + path, nil
}

func plainTextPDF(text string) (string, error) {
	if len(text) > maxToolText || strings.TrimSpace(text) == "" {
		return "", errors.New("provide non-empty PDF text up to 64 KiB")
	}
	var lines []string
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, line := range strings.Split(text, "\n") {
		var encoded strings.Builder
		column := 0
		for _, r := range line {
			if r == '\t' {
				r = ' '
			}
			if !(r >= 32 && r <= 126 || r >= 160 && r <= 255) {
				return "", fmt.Errorf("character %q is not supported in plain-text PDFs", r)
			}
			if column == 55 {
				lines = append(lines, encoded.String())
				encoded.Reset()
				column = 0
			}
			switch {
			case r >= 160:
				fmt.Fprintf(&encoded, "\\%03o", r)
			case r == '(' || r == ')' || r == '\\':
				encoded.WriteByte('\\')
				encoded.WriteRune(r)
			default:
				encoded.WriteRune(r)
			}
			column++
		}
		lines = append(lines, encoded.String())
	}

	var pdf strings.Builder
	pdf.WriteString("%PDF-1.4\n")
	offsets := []int{0}
	writeObject := func(body string) {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", len(offsets)-1, body)
	}
	writeObject("<< /Type /Catalog /Pages 2 0 R >>")

	const linesPerPage = 32
	pages := (len(lines) + linesPerPage - 1) / linesPerPage
	var kids strings.Builder
	for page := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", 4+page*2)
	}
	writeObject(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), pages))
	writeObject("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	for page := range pages {
		writeObject(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+page*2))
		var content strings.Builder
		content.WriteString("BT /F1 16 Tf 20 TL 54 730 Td\n")
		for _, line := range lines[page*linesPerPage : min((page+1)*linesPerPage, len(lines))] {
			fmt.Fprintf(&content, "(%s) Tj T*\n", line)
		}
		content.WriteString("ET\n")
		writeObject(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", content.Len(), content.String()))
	}
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return pdf.String(), nil
}
