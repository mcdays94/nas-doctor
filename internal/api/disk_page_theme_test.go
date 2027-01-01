package api

import "testing"

// The theme's colours are defined on body.theme-clean. With the background
// and the text colour on html, the Clean disk page kept Midnight's near-black
// background under dark text.
func TestDiskPage_TakesItsColoursFromTheTheme(t *testing.T) {
	css := themeCSS(t, DiskDetailPage)
	body, ok := topLevelDecls(css, "body")
	if !ok {
		t.Fatal("disk_detail.html has no body rule")
	}
	if body["background"] != "var(--bg-base)" || body["color"] != "var(--text-primary)" {
		t.Errorf("body should set the theme's background and text colour, got %v", body)
	}
	if html, _ := topLevelDecls(css, "html"); html["background"] != "" || html["color"] != "" {
		t.Errorf("html is outside body.theme-*, so it must not set colours: %v", html)
	}
}
