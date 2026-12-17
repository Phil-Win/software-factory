package factory

import "testing"

func TestMarkerRoundTrip(t *testing.T) {
	body := "Do the thing\n\n" + Marker("C0123456789", "1734400000.123456", "do-the-thing", "2026-12-17")
	ch, th, slug, date, ok := ParseMarker(body)
	if !ok || ch != "C0123456789" || th != "1734400000.123456" || slug != "do-the-thing" || date != "2026-12-17" {
		t.Fatalf("%v %s %s %s %s", ok, ch, th, slug, date)
	}
	if _, _, _, _, ok := ParseMarker("no marker"); ok {
		t.Fatal("want no marker")
	}
}

func TestSlugTitle(t *testing.T) {
	cases := map[string]string{
		"Add a CSV export to the Sell plan!": "add-a-csv-export-to-the-sell-plan",
		"   ":                                "request",
		"Make the grading analytics tab load faster for big sets please": "make-the-grading-analytics-tab-load-fast",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Title("first line\nsecond"); got != "first line" {
		t.Errorf("Title = %q", got)
	}
}

func TestTitleStripsSlackLinks(t *testing.T) {
	in := "Our <https://admin.example.com/sealed-breaks|admin.example.com/sealed-breaks> and <https://x.y> crash"
	want := "Our admin.example.com/sealed-breaks and https://x.y crash"
	if got := Title(in); got != want {
		t.Fatalf("Title = %q", got)
	}
}
