package api

import (
	"strings"
	"testing"

	"github.com/mcdays94/nas-doctor/internal"
)

// Seven pages and the report used to be wider than a phone, so the page slid
// sideways under every scroll. The slogan in the header was the widest part.

func TestPages_SloganIsHiddenOnPhones(t *testing.T) {
	for name, css := range map[string]struct{ tpl, query string }{
		"shared.css": {"<style>" + SharedCSS + "</style>", "max-width:1050px"},
		"midnight":   {DashboardMidnight, "max-width:768px"},
		"clean":      {DashboardClean, "max-width:768px"},
	} {
		t.Run(name, func(t *testing.T) {
			compact := themeCSS(t, css.tpl)
			base, _ := topLevelRule(compact, ".logo-slogan")
			for _, b := range mediaBlocks(compact, css.query) {
				if b.start > base && strings.Contains(strings.ReplaceAll(b.body, ";}", "}"), ".logo-slogan{display:none}") {
					return
				}
			}
			t.Errorf("no @media(%s) block after the base rule hides .logo-slogan", css.query)
		})
	}
}

// On the report, a column count written on the element itself beats the
// phone layout, which then can't narrow that grid.
func TestReport_NarrowScreensGetNarrowGrids(t *testing.T) {
	html := GenerateReport(&internal.Snapshot{
		System: internal.SystemInfo{Hostname: "tower"},
		GPU: &internal.GPUInfo{Available: true, GPUs: []internal.GPUDevice{
			{Name: "Arc A380", Vendor: "intel"}, {Name: "Arc A310", Vendor: "intel"},
		}},
	})
	if strings.Contains(html, `style="grid-template-columns`) {
		t.Error("a grid in the report sets its columns inline, so phones can't change them")
	}

	// "screen" keeps the printed report the same whatever the window's size.
	css := strings.ReplaceAll(themeCSS(t, html), "@media screen and(", "@media(")
	blocks := mediaBlocks(css, "max-width:800px")
	if len(blocks) != 1 || !strings.Contains(html, "@media screen and (max-width: 800px)") {
		t.Fatalf("want one @media screen and (max-width: 800px) block, got %d", len(blocks))
	}
	for _, rule := range []string{
		".cover-meta,.stats-grid{grid-template-columns:1fr 1fr;}",
		".sparks svg{max-width:100%;}",
		".table-wrap{overflow-x:auto;}",
	} {
		if !strings.Contains(blocks[0].body, rule) {
			t.Errorf("the phone layout should have %s", rule)
		}
	}
}
