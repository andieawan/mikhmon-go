// Package vtpl mengubah template voucher Mikhmon (PHP) menjadi Go html/template,
// sehingga template lama bisa ditempel apa adanya ke Go-Router.
//
// Sintaks PHP yang didukung:
//
//	<?= $var; ?>                     -> nilai variabel
//	<?= " [$num]"; ?>                -> teks dengan variabel di dalam kutip
//	<?php if ($var == "x") { ?>      -> kondisi (== atau !=)
//	<?php } elseif ($var == "x") { ?>
//	<?php } else { ?>
//	<?php } ?>
//
// Selain itu juga boleh langsung memakai sintaks Go template: {{.username}}.
package vtpl

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html/template"
	"regexp"
	"strings"

	"github.com/skip2/go-qrcode"
)

// Variabel yang tersedia (nama sama dengan Mikhmon).
var Vars = []string{"hotspotname", "num", "usermode", "username", "password", "validity", "timelimit",
	"datalimit", "price", "profile", "comment", "dnsname", "urilogin", "logo", "qr", "qrcode", "qrimg"}

var (
	reEchoVar  = regexp.MustCompile(`<\?=\s*\$(\w+)\s*;?\s*\?>`)
	reEchoStr  = regexp.MustCompile(`<\?=\s*"([^"]*)"\s*;?\s*\?>`)
	reIf       = regexp.MustCompile(`<\?php\s+if\s*\(\s*\$(\w+)\s*(==|!=)\s*["']([^"']*)["']\s*\)\s*\{\s*\?>`)
	reElseIf   = regexp.MustCompile(`<\?php\s*\}\s*else\s*if\s*\(\s*\$(\w+)\s*(==|!=)\s*["']([^"']*)["']\s*\)\s*\{\s*\?>`)
	reElse     = regexp.MustCompile(`<\?php\s*\}\s*else\s*\{\s*\?>`)
	reEnd      = regexp.MustCompile(`<\?php\s*\}\s*;?\s*\?>`)
	reInnerVar = regexp.MustCompile(`\$(\w+)`)
)

func cond(name, op, val string) string {
	fn := "eq"
	if op == "!=" {
		fn = "ne"
	}
	return fmt.Sprintf(`%s (print .%s) %q`, fn, strings.ToLower(name), val)
}

// Convert mengubah teks template Mikhmon (PHP) ke sintaks Go template.
func Convert(src string) (string, error) {
	s := strings.ReplaceAll(src, "elseif", "else if")
	s = reElseIf.ReplaceAllStringFunc(s, func(m string) string {
		p := reElseIf.FindStringSubmatch(m)
		return "{{else if " + cond(p[1], p[2], p[3]) + "}}"
	})
	s = reIf.ReplaceAllStringFunc(s, func(m string) string {
		p := reIf.FindStringSubmatch(m)
		return "{{if " + cond(p[1], p[2], p[3]) + "}}"
	})
	s = reElse.ReplaceAllString(s, "{{else}}")
	s = reEnd.ReplaceAllString(s, "{{end}}")
	s = reEchoVar.ReplaceAllStringFunc(s, func(m string) string {
		return "{{." + strings.ToLower(reEchoVar.FindStringSubmatch(m)[1]) + "}}"
	})
	s = reEchoStr.ReplaceAllStringFunc(s, func(m string) string {
		inner := reEchoStr.FindStringSubmatch(m)[1]
		return reInnerVar.ReplaceAllStringFunc(inner, func(v string) string { return "{{." + strings.ToLower(v[1:]) + "}}" })
	})
	if i := strings.Index(s, "<?"); i >= 0 {
		end := i + 60
		if end > len(s) {
			end = len(s)
		}
		return "", fmt.Errorf("bagian PHP ini tidak didukung: %q", s[i:end])
	}
	return s, nil
}

// Compile mengonversi lalu mem-parse template.
func Compile(name, src string) (*template.Template, error) {
	conv, err := Convert(src)
	if err != nil {
		return nil, err
	}
	t, err := template.New(name).Option("missingkey=zero").Parse(conv)
	if err != nil {
		return nil, fmt.Errorf("template tidak valid: %w", err)
	}
	return t, nil
}

// RenderAll merender satu template untuk banyak voucher.
func RenderAll(t *template.Template, data []map[string]any) (template.HTML, error) {
	var buf bytes.Buffer
	for _, d := range data {
		if err := t.Execute(&buf, d); err != nil {
			return "", err
		}
		buf.WriteByte('\n')
	}
	return template.HTML(buf.String()), nil
}

// RenderEach merender satu template per voucher (untuk ditata per lembar kertas).
func RenderEach(t *template.Template, data []map[string]any) ([]template.HTML, error) {
	out := make([]template.HTML, 0, len(data))
	var buf bytes.Buffer
	for _, d := range data {
		buf.Reset()
		if err := t.Execute(&buf, d); err != nil {
			return nil, err
		}
		out = append(out, template.HTML(buf.String()))
	}
	return out, nil
}

// QR menghasilkan data URI PNG kode QR, ukuran px persegi.
func QR(text string, px int) (template.URL, error) {
	png, err := qrcode.Encode(text, qrcode.Medium, px)
	if err != nil {
		return "", err
	}
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)), nil
}

// QRTag: <img class="qrcode"> seperti variabel $qrcode di Mikhmon.
func QRTag(text string) template.HTML {
	u, err := QR(text, 256)
	if err != nil {
		return ""
	}
	return template.HTML(`<img class="qrcode" alt="QR" src="` + string(u) + `">`)
}
