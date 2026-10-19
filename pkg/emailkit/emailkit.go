// Package emailkit builds the transactional email of Livento: one responsive HTML layout with inline CSS (what mail
// clients need) and the matching plain-text alternative, from a small set of blocks.
//
// Every string handed to a block is escaped here, so a workspace name, a plan name or a merchant text can never become
// markup. A button is only drawn for an https address. Colours live in the palette below and nowhere else.
package emailkit

import (
	"crypto/rand"
	"encoding/hex"
	"html"
	"net/url"
	"os"
	"strings"
)

// Palette is taken from the logo (blue to cyan gradient). Change colours here only.
const (
	colorPrimary   = "#0A6CE8" // buttons, links, header bar
	colorPrimaryHi = "#22D3F0" // the cyan end of the logo gradient
	colorInk       = "#0B1F3A" // titles
	colorBody      = "#33445C" // body text
	colorMuted     = "#5B6B85" // footer, labels (4.5:1 or better on white and on the soft boxes)
	colorPage      = "#F2F6FC" // page background
	colorCard      = "#FFFFFF"
	colorLine      = "#E3EAF5"
	colorSoft      = "#EEF5FE" // soft boxes
)

// Company is printed in the footer of every message.
const (
	companyName    = "NOVA"
	productName    = "Livento"
	companyAddress = "437/14 Hoàng Văn Thụ, phường Tân Sơn Nhất, TP. Hồ Chí Minh"
	companyPhone   = "0559 371 255"
	defaultWebURL  = "https://studio.livento.id.vn"
)

// Brand carries the addresses a message links to. Build it with BrandFromEnv.
type Brand struct {
	WebURL  string // site root, no trailing slash
	LogoURL string
}

// BrandFromEnv reads PUBLIC_WEB_URL (the same variable the invitation link already uses).
func BrandFromEnv() Brand {
	return NewBrand(os.Getenv("PUBLIC_WEB_URL"))
}

// NewBrand derives the logo address from the site root: the logo is served as a static file of the Studio.
func NewBrand(webURL string) Brand {
	webURL = strings.TrimRight(strings.TrimSpace(webURL), "/")
	if !isHTTPS(webURL) {
		webURL = defaultWebURL
	}
	return Brand{WebURL: webURL, LogoURL: webURL + "/email/logo.png"}
}

// StudioURL is the address of the studio inside the site (used by the buttons of the commerce messages).
func (b Brand) StudioURL() string { return b.WebURL + "/studio" }

// Button is the one call to action of a message.
type Button struct {
	Label string
	URL   string
}

// Message is everything a transactional email says.
type Message struct {
	Title     string  // the heading inside the message
	Preheader string  // the grey preview line some clients show next to the subject
	Blocks    []Block // body
	Button    *Button // optional call to action
	Note      string  // small print under the button (expiry, "if this was not you...")
}

// Block is one piece of the body. Implementations are in this package so escaping stays in one place.
type Block interface {
	html() string
	text() string
}

// Paragraph is a body paragraph (plain text, escaped).
func Paragraph(s string) Block { return paragraph(s) }

// Facts is a table of label/value rows: Facts("Số tiền", "999.000 ₫", "Mã đơn", "123").
func Facts(pairs ...string) Block { return facts(pairs) }

// Code is a short code shown large (an OTP).
func Code(s string) Block { return code(s) }

// Callout is a soft highlighted note.
func Callout(s string) Block { return callout(s) }

type paragraph string
type facts []string
type code string
type callout string

func esc(s string) string { return html.EscapeString(s) }

// newRef returns the short reference printed as the very last line of every message. It is different in every email, so
// Gmail does not see a footer identical to an earlier message of the same conversation and fold it behind its "..."
// button ("trimmed content"); it also gives the customer something to quote to support. A variable so tests can pin it.
var newRef = func() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "00000000"
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func (p paragraph) html() string {
	return `<p style="margin:0 0 16px 0;font-size:15px;line-height:1.65;color:` + colorBody + `;">` + esc(string(p)) + `</p>`
}
func (p paragraph) text() string { return string(p) + "\n\n" }

func (f facts) html() string {
	var b strings.Builder
	b.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px 0;border:1px solid ` + colorLine + `;border-radius:10px;border-collapse:separate;background:` + colorSoft + `;">`)
	rows := len(f) / 2
	for i := 0; i < rows; i++ {
		border := ""
		if i < rows-1 {
			border = `border-bottom:1px solid ` + colorLine + `;`
		}
		b.WriteString(`<tr><td style="padding:12px 16px;font-size:13px;color:` + colorMuted + `;width:38%;` + border + `">` + esc(f[2*i]) +
			`</td><td style="padding:12px 16px;font-size:15px;font-weight:600;color:` + colorInk + `;text-align:right;` + border + `">` + esc(f[2*i+1]) + `</td></tr>`)
	}
	b.WriteString(`</table>`)
	return b.String()
}
func (f facts) text() string {
	var b strings.Builder
	for i := 0; i+1 < len(f); i += 2 {
		b.WriteString(f[i] + ": " + f[i+1] + "\n")
	}
	return b.String() + "\n"
}

func (c code) html() string {
	return `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:4px 0 20px 0;"><tr><td align="center" style="padding:18px 12px;background:` + colorSoft + `;border:1px dashed ` + colorPrimary +
		`;border-radius:10px;font-family:'Courier New',Courier,monospace;font-size:34px;font-weight:700;letter-spacing:10px;color:` + colorInk + `;">` + esc(string(c)) + `</td></tr></table>`
}
func (c code) text() string { return "    " + string(c) + "\n\n" }

func (c callout) html() string {
	return `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 20px 0;"><tr><td style="padding:12px 16px;background:` + colorSoft +
		`;border-left:4px solid ` + colorPrimaryHi + `;border-radius:6px;font-size:14px;line-height:1.6;color:` + colorBody + `;">` + esc(string(c)) + `</td></tr></table>`
}
func (c callout) text() string { return string(c) + "\n\n" }

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// Render returns the HTML and the plain-text alternative of the message.
func (m Message) Render(b Brand) (htmlBody, textBody string) {
	if b.WebURL == "" {
		b = NewBrand("")
	}
	ref := newRef()
	var body, plain strings.Builder
	for _, block := range m.Blocks {
		body.WriteString(block.html())
		plain.WriteString(block.text())
	}
	button, buttonText := "", ""
	if m.Button != nil && isHTTPS(m.Button.URL) && strings.TrimSpace(m.Button.Label) != "" {
		button = `<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="margin:8px 0 20px 0;"><tr><td align="center" bgcolor="` + colorPrimary +
			`" style="border-radius:8px;background:` + colorPrimary + `;"><a href="` + esc(m.Button.URL) + `" target="_blank" style="display:inline-block;padding:13px 28px;font-size:15px;font-weight:700;color:#FFFFFF;text-decoration:none;border-radius:8px;">` +
			esc(m.Button.Label) + `</a></td></tr></table>`
		buttonText = m.Button.Label + ": " + m.Button.URL + "\n\n"
	}
	note := ""
	if strings.TrimSpace(m.Note) != "" {
		note = `<p style="margin:0 0 8px 0;font-size:13px;line-height:1.6;color:` + colorMuted + `;">` + esc(m.Note) + `</p>`
	}
	pre := ""
	if strings.TrimSpace(m.Preheader) != "" {
		pre = `<div style="display:none;max-height:0;overflow:hidden;opacity:0;color:transparent;mso-hide:all;">` + esc(m.Preheader) + `</div>`
	}
	footer := esc(companyName) + ` · ` + esc(productName) + `<br>` + esc(companyAddress) + `<br>Điện thoại: ` + esc(companyPhone) +
		` · <a href="` + esc(b.WebURL) + `" style="color:` + colorMuted + `;text-decoration:underline;">` + esc(strings.TrimPrefix(b.WebURL, "https://")) + `</a>`

	htmlBody = `<!doctype html><html lang="vi"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<meta name="color-scheme" content="light"><meta name="supported-color-schemes" content="light"><title>` + esc(m.Title) + `</title></head>` +
		`<body style="margin:0;padding:0;background:` + colorPage + `;font-family:-apple-system,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;">` + pre +
		`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" bgcolor="` + colorPage + `" style="background:` + colorPage + `;"><tr><td align="center" style="padding:28px 12px;">` +
		`<table role="presentation" width="600" cellpadding="0" cellspacing="0" border="0" style="width:100%;max-width:600px;background:` + colorCard + `;border-radius:14px;border:1px solid ` + colorLine + `;overflow:hidden;">` +
		`<tr><td height="6" style="height:6px;line-height:6px;font-size:6px;background:` + colorPrimary + `;background-image:linear-gradient(90deg,` + colorPrimary + `,` + colorPrimaryHi + `);">&nbsp;</td></tr>` +
		`<tr><td style="padding:26px 32px 4px 32px;"><table role="presentation" cellpadding="0" cellspacing="0" border="0"><tr>` +
		`<td style="vertical-align:middle;"><img src="` + esc(b.LogoURL) + `" width="38" height="48" alt="` + esc(productName) + `" style="display:block;border:0;"></td>` +
		`<td style="vertical-align:middle;padding-left:12px;font-size:22px;font-weight:800;letter-spacing:.3px;color:` + colorInk + `;">` + esc(productName) + `</td></tr></table></td></tr>` +
		`<tr><td style="padding:18px 32px 8px 32px;"><h1 style="margin:0 0 16px 0;font-size:22px;line-height:1.3;color:` + colorInk + `;">` + esc(m.Title) + `</h1>` +
		body.String() + button + note + `</td></tr>` +
		`<tr><td style="padding:18px 32px 26px 32px;border-top:1px solid ` + colorLine + `;font-size:12px;line-height:1.7;color:` + colorMuted + `;">` + footer +
		`<br>Đây là email hệ thống tự động, vui lòng không trả lời.<br>Mã tham chiếu: ` + esc(ref) + `</td></tr></table></td></tr></table></body></html>`

	var t strings.Builder
	t.WriteString(strings.ToUpper(productName) + "\n" + m.Title + "\n\n")
	t.WriteString(plain.String())
	t.WriteString(buttonText)
	if strings.TrimSpace(m.Note) != "" {
		t.WriteString(m.Note + "\n\n")
	}
	t.WriteString("--\n" + companyName + " · " + productName + "\n" + companyAddress + "\nĐiện thoại: " + companyPhone + "\n" + b.WebURL + "\nĐây là email hệ thống tự động, vui lòng không trả lời.\nMã tham chiếu: " + ref + "\n")
	return htmlBody, t.String()
}
