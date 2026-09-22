package site

import (
	"encoding/xml"
	"os"
	"path/filepath"
)

// sitemapURL is one <url> entry.
type sitemapURL struct {
	Loc     string `xml:"loc"`
	Lastmod string `xml:"lastmod,omitempty"`
}

// sitemapURLSet is the top-level <urlset>.
type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

// WriteSitemap emits sitemap.xml at dir (the page's own directory): the
// index, and — when withPages is true, matching whatever -pages just did —
// the rules glossary plus one entry per reported server. It reads the
// server list off p.Servers rather than the directory, so the two can never
// disagree about what a server's path is; withPages exists because those
// pages exist on disk only when WritePages was actually called, and a
// sitemap entry for a page nobody wrote is a dead link a crawler follows on
// our word alone. Lastmod is the run's AsOfDate on every entry: there is one
// generation date for the whole site, not one per page.
func WriteSitemap(dir string, p *Page, withPages bool) error {
	set := sitemapURLSet{Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	add := func(path string) {
		set.URLs = append(set.URLs, sitemapURL{Loc: p.SiteURL + path, Lastmod: p.AsOfDate})
	}
	add("")
	if withPages {
		add("rules/")
		for _, s := range p.Servers {
			add("s/" + s.Server + "/")
		}
	}
	b, err := xml.MarshalIndent(set, "", "  ")
	if err != nil {
		return err
	}
	out := append([]byte(xml.Header), b...)
	out = append(out, '\n')
	return os.WriteFile(filepath.Join(dir, "sitemap.xml"), out, 0o644)
}

// WriteRobots emits robots.txt at dir, gated by p.Public exactly like the
// page's own <meta name="robots">: false disallows everything and names no
// sitemap, so a crawler is told nothing about pages it must not index; true
// allows everything and points at sitemap.xml.
func WriteRobots(dir string, p *Page) error {
	body := "User-agent: *\nDisallow: /\n"
	if p.Public {
		body = "User-agent: *\nAllow: /\n\nSitemap: " + p.SiteURL + "sitemap.xml\n"
	}
	return os.WriteFile(filepath.Join(dir, "robots.txt"), []byte(body), 0o644)
}
