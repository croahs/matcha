package view

import (
	"reflect"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestExtractLinks(t *testing.T) {
	body := `<p>Read <a href="https://nrk.no/a">the
	  <b>story</b></a> or <a href="https://nrk.no/a">again</a>.</p>
<ul><li><a href="https://example.com/list">In a list</a></li></ul>
<blockquote><a href="www.quoted.org">quoted</a></blockquote>
<a href="https://img.example.com/x"><img src="x.png" alt="Banner"></a>
<a href="mailto:hei@example.com">Write us</a>
<a href="javascript:alert(1)">bad</a><a href="#top">anchor</a><a href="/relative">rel</a>`
	got := extractLinks([]byte(body))
	want := []Link{
		{URL: "https://nrk.no/a", Text: "the story"},
		{URL: "https://example.com/list", Text: "In a list"},
		{URL: "https://www.quoted.org", Text: "quoted"},
		{URL: "https://img.example.com/x", Text: "Banner"},
		{URL: "mailto:hei@example.com", Text: "Write us"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestRenderBodyListsLinksOfPlainText(t *testing.T) {
	style := lipgloss.NewStyle()
	rendered, err := RenderBody("See https://example.com/page and\n- https://example.org/item", "text/plain", nil, style, style, style, RenderOptions{DisableImages: true})
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, l := range rendered.Links {
		urls = append(urls, l.URL)
	}
	want := []string{"https://example.com/page", "https://example.org/item"}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("links = %v, want %v", urls, want)
	}
}
