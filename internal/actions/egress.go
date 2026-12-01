package actions

import (
	"context"
	"fmt"
	"strings"
)

const (
	egressRuleset  = "/var/lib/josjis-agent/egress.nft"
	egressBootUnit = "josjis-egress.service"
)

// egressMode is what a site's code may do on the network.
func egressMode(s Site) string {
	if s.Isolated {
		return "isolated"
	}
	switch s.Egress {
	case "off", "strict":
		return s.Egress
	}
	return "smtp"
}

// renderEgress writes nftables rules keyed on the user a site runs as, so they
// follow the site's code wherever it connects from. Only the table "josjis_egress"
// is replaced. The default blocks outgoing mail (a hacked site is most often
// used to send spam); "strict" lets the site reach only the web and DNS.
func renderEgress(sites []Site, uidOf func(string) (int, bool)) string {
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\ntable inet josjis_egress\ndelete table inet josjis_egress\n")
	var rules []string
	for _, s := range sortedSites(sites) {
		if s.Kind != "php" && s.Kind != "app" {
			continue
		}
		uid, ok := uidOf(siteUser(s.Domain))
		if !ok {
			continue
		}
		switch egressMode(s) {
		case "smtp":
			rules = append(rules, fmt.Sprintf("\t\tmeta skuid %d tcp dport { 25, 465, 587, 2525 } reject with tcp reset comment \"%s\"", uid, siteUser(s.Domain)))
		case "isolated":
			rules = append(rules,
				fmt.Sprintf("\t\tmeta skuid %d oifname \"lo\" accept comment \"%s isolated\"", uid, siteUser(s.Domain)),
				fmt.Sprintf("\t\tmeta skuid %d reject with icmpx type admin-prohibited", uid))
		case "strict":
			u := siteUser(s.Domain)
			rules = append(rules,
				fmt.Sprintf("\t\tmeta skuid %d oifname \"lo\" accept comment \"%s\"", uid, u),
				fmt.Sprintf("\t\tmeta skuid %d udp dport 53 accept", uid),
				fmt.Sprintf("\t\tmeta skuid %d tcp dport { 53, 80, 443 } accept", uid),
				fmt.Sprintf("\t\tmeta skuid %d reject with icmpx type admin-prohibited", uid))
		}
	}
	if len(rules) == 0 {
		return b.String()
	}
	b.WriteString("table inet josjis_egress {\n\tchain output {\n\t\ttype filter hook output priority 0; policy accept;\n")
	for _, r := range rules {
		b.WriteString(r + "\n")
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

// applyEgress makes the network rules match the sites. It needs nftables,
// which the user installs; without it nothing is enforced, and the status says so.
func applyEgress(ctx context.Context, env *Env, sites []Site) (enforced bool, err error) {
	if !fwInstalled(ctx, env) {
		return false, nil
	}
	uidOf := func(name string) (int, bool) {
		uid, _, err := lookupUser(env, name)
		return uid, err == nil
	}
	text := renderEgress(sites, uidOf)
	if err := env.Files.WriteAtomic(egressRuleset, []byte(text), 0o600); err != nil {
		return false, &Error{Code: CodeFailed, Message: "the network rules could not be written"}
	}
	if _, err := nftRun(ctx, env, "-c", "-f", egressRuleset); err != nil {
		return false, &Error{Code: CodeFailed, Message: "nftables rejected the network rules"}
	}
	if _, err := nftRun(ctx, env, "-f", egressRuleset); err != nil {
		return false, &Error{Code: CodeFailed, Message: "the network rules could not be applied"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "enable", "--", egressBootUnit); err != nil {
		return true, &Error{Code: CodeFailed, Message: "the network rules are active but will not load at boot"}
	}
	return true, nil
}
