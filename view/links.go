package view

import (
	"bytes"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// Link is a hyperlink in an email body, in document order.
type Link struct {
	URL  string
	Text string
}

// extractLinks lists the distinct links of an HTML body that can be opened
// (http, https and mailto), with the visible text of their first occurrence.
// It reads the HTML itself rather than the rendered text, so links inside
// list items and quotes, whose targets the renderer drops, are included.
func extractLinks(htmlBody []byte) []Link {
	var links []Link
	seen := make(map[string]int)
	z := html.NewTokenizer(bytes.NewReader(htmlBody))

	var href string
	var text, alt strings.Builder
	inLink := false
	finish := func() {
		inLink = false
		u, ok := openableURL(href)
		if !ok {
			return
		}
		label := strings.Join(strings.Fields(text.String()), " ")
		if label == "" {
			label = strings.Join(strings.Fields(alt.String()), " ")
		}
		if i, dup := seen[u]; dup {
			if links[i].Text == "" {
				links[i].Text = label
			}
			return
		}
		seen[u] = len(links)
		links = append(links, Link{URL: u, Text: label})
	}

	for {
		switch z.Next() {
		case html.ErrorToken:
			if inLink {
				finish()
			}
			return links
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			switch tok.Data {
			case "a":
				if inLink {
					finish()
				}
				href = attr(tok, "href")
				text.Reset()
				alt.Reset()
				inLink = href != ""
			case "img":
				if inLink {
					alt.WriteString(" " + attr(tok, "alt"))
				}
			case "br", "p", "div", "td", "li":
				if inLink {
					text.WriteString(" ")
				}
			}
		case html.EndTagToken:
			if tok := z.Token(); tok.Data == "a" && inLink {
				finish()
			}
		case html.TextToken:
			if inLink {
				text.Write(z.Text())
			}
		case html.CommentToken, html.DoctypeToken:
		}
	}
}

func attr(tok html.Token, name string) string {
	for _, a := range tok.Attr {
		if a.Key == name {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

// openableURL normalizes href and reports whether it is a link worth opening.
func openableURL(href string) (string, bool) {
	if href == "" || hasTerminalControls(href) {
		return "", false
	}
	if strings.HasPrefix(strings.ToLower(href), "www.") {
		href = "https://" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return "", false
		}
	case "mailto":
		if u.Opaque == "" && u.Query().Get("to") == "" {
			return "", false
		}
	default:
		return "", false
	}
	return href, true
}
