package engine

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
)

func TestFiltersAndSelectors(t *testing.T) {
	if got := ParseSize("12.5 GiB"); got != int64(12.5*1024*1024*1024) {
		t.Fatalf("ParseSize unexpected: %d", got)
	}
	if got := ExtractQueryParam("/details.php?id=98765&hit=1", "id"); got != "98765" {
		t.Fatalf("ExtractQueryParam unexpected: %q", got)
	}
	if got := ApplyFilters("  /download.php?id=42  ", []site.FilterSpec{
		{Name: "trim"},
		{Name: "querystring", Args: []string{"id"}},
		{Name: "prepend", Args: []string{"/details.php?id="}},
	}); got != "/details.php?id=42" {
		t.Fatalf("ApplyFilters pipeline unexpected: %q", got)
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`
		<table><tr id="row-1">
			<td><a href="details.php?id=101" title="Sample.2026.1080p">Sample</a></td>
			<td class="size">4.5 GB</td>
		</tr></table>
	`))
	if err != nil {
		t.Fatalf("parse html: %v", err)
	}
	row := doc.Find("tr").First()
	id := ExtractField(row, site.FieldSelector{
		Selector: []string{"a[href*='details.php']:first"},
		Attr:     "href",
		Filters:  []site.FilterSpec{{Name: "querystring", Args: []string{"id"}}},
	})
	if id != "101" {
		t.Fatalf("expected id=101, got %q", id)
	}
	size := ExtractField(row, site.FieldSelector{
		Selector: []string{"td.size"},
		Filters:  []site.FilterSpec{{Name: "parseSize"}},
	})
	if size == "" || size == "0" {
		t.Fatalf("expected parsed size bytes, got %q", size)
	}
}

func TestJSONPathAndRSS(t *testing.T) {
	doc, err := DecodeJSON([]byte(`{"code":"0","data":{"items":[{"id":7,"name":"Demo"}]}}`))
	if err != nil {
		t.Fatalf("DecodeJSON: %v", err)
	}
	if got := ValueString(LookupJSON(doc, "data.items.0.name")); got != "Demo" {
		t.Fatalf("expected Demo, got %q", got)
	}
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Test</title>
<item><title>Movie.2026.2160p</title><link>https://example.org/details.php?id=1</link>
<guid>item-1</guid><enclosure url="https://example.org/download.php?id=1" length="1048576" type="application/x-bittorrent"/>
</item></channel></rss>`
	items, err := ParseRSSFeed(5, "TestSite", []byte(rss), 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("ParseRSSFeed failed: len=%d err=%v", len(items), err)
	}
	if items[0].Resource.SizeBytes != 1048576 || items[0].ItemKey == "" {
		t.Fatalf("unexpected rss item: %+v", items[0])
	}
}
