package actions

import (
	"errors"
	"log/slog"
	"os"
	"slices"
)

// BackfillSiteProducts is a one-time, safe migration run when the agent starts:
// a PHP site recorded before Site.Product existed has an empty product, so the
// panel would not know it is WordPress, Nextcloud or Joomla. For each such site
// it sets the product only when exactly one rule matches:
//
//   - the preset is "nextcloud";
//   - public/wp-config.php is a regular file (WordPress);
//   - public/configuration.php is a regular file and public/administrator is a
//     folder (Joomla).
//
// The checks go through env.Files, which for a site's folder works by file
// descriptor and never follows a link, so a link a site planted does not
// count. Nothing is walked. A non-empty product is never changed, a site that
// cannot be checked is logged and left as it is, and only the site record is
// written (no web server file depends on the product). It returns how many
// sites it set; running it again changes nothing.
func BackfillSiteProducts(env *Env, log *slog.Logger) int {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		log.Warn("product backfill: the site list could not be read", "error", err)
		return 0
	}
	n := 0
	for i := range list {
		s := &list[i]
		if s.Kind != "php" || s.Product != "" {
			continue
		}
		p, err := detectProduct(env, *s)
		if err != nil {
			log.Warn("product backfill: a site could not be checked", "domain", s.Domain, "error", err)
			continue
		}
		if p != "" {
			s.Product = p
			n++
		}
	}
	if n == 0 {
		return 0
	}
	if err := saveSites(env, list); err != nil {
		log.Warn("product backfill: the site list could not be saved", "error", err)
		return 0
	}
	log.Info("product backfill: sites got a product", "count", n)
	return n
}

// detectProduct returns the product of a site with none, or "" when no rule or
// more than one rule matches.
func detectProduct(env *Env, s Site) (string, error) {
	pub := webRoot + "/" + s.Domain + "/public"
	var found []string
	if s.Preset == "nextcloud" {
		found = append(found, productNextcloud)
	}
	wp, err := isRegularFile(env, pub+"/wp-config.php")
	if err != nil {
		return "", err
	}
	if wp {
		found = append(found, productWordPress)
	}
	cfg, err := isRegularFile(env, pub+"/configuration.php")
	if err != nil {
		return "", err
	}
	if cfg && isFolder(env, pub, "administrator") {
		found = append(found, productJoomla)
	}
	if len(found) != 1 {
		return "", nil
	}
	return found[0], nil
}

// isRegularFile reports whether p is a regular file; a missing file, a link or
// anything else is "no", any other failure is an error.
func isRegularFile(env *Env, p string) (bool, error) {
	_, err := env.Files.Size(p)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrNotRegular):
		return false, nil
	}
	return false, err
}

// isFolder reports whether dir/name is a folder and not a link to one: it must
// be listed, and reading it as a folder fails for a file and, under /var/www
// where every step refuses links, for a link.
func isFolder(env *Env, dir, name string) bool {
	names, err := env.Files.ReadDir(dir)
	if err != nil || !slices.Contains(names, name) {
		return false
	}
	_, err = env.Files.ReadDir(dir + "/" + name)
	return err == nil
}
