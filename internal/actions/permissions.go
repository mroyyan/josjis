package actions

import (
	"context"
	"encoding/json"
	"sort"
	"time"
)

// Effect says in one word what an action can do to the server.
const (
	EffectRead        = "reads"
	EffectChange      = "changes"
	EffectDestructive = "destructive"
)

type permissionInfo struct {
	Effect string
	Text   string
}

// permissionDocs describes every action in plain language. A test fails when an
// action has no entry (or an entry has no action), so the list the panel shows
// can never drift from what the agent can really do.
var permissionDocs = map[string]permissionInfo{
	"system.info":          {EffectRead, "Reads host name, uptime, load and memory."},
	"service.status":       {EffectRead, "Asks systemd whether one managed service is running."},
	"service.restart":      {EffectChange, "Restarts one managed service (web server, database, runtime)."},
	"component.list":       {EffectRead, "Lists which optional packages are installed."},
	"php.ext.list":         {EffectRead, "Lists the extra extensions of one PHP version and which are installed."},
	"php.ext.install":      {EffectChange, "Installs one extension from a fixed list for one PHP version, from the system repositories, in a sandboxed unit."},
	"php.ext.remove":       {EffectChange, "Removes one extension of one PHP version."},
	"remote.get":           {EffectRead, "Shows where backups are copied to (the secret key is never shown)."},
	"remote.set":           {EffectChange, "Saves the S3-compatible storage that backups are copied to, with its secret key kept readable by root only."},
	"remote.clear":         {EffectChange, "Forgets the remote storage settings and its secret key."},
	"remote.test":          {EffectRead, "Writes and deletes a tiny file in the remote storage, in a sandboxed unit with network access and nothing else."},
	"remote.push":          {EffectChange, "Copies one backup file (already encrypted) to the remote storage, in a sandboxed unit."},
	"site.hosts":           {EffectChange, "Sets the extra host names of a site: aliases that serve it and hosts that redirect to its main domain."},
	"cron.save":            {EffectChange, "Creates or changes a scheduled task of a PHP site: one PHP script of the site or one listed WordPress task, run by a systemd timer as the site's own user in a sandbox."},
	"cron.delete":          {EffectChange, "Removes a scheduled task and its timer."},
	"cron.run":             {EffectChange, "Starts a scheduled task now."},
	"cron.list":            {EffectRead, "Lists scheduled tasks with their last and next run."},
	"cron.log":             {EffectRead, "Shows the last output of one scheduled task from the system journal."},
	"site.stats":           {EffectRead, "Counts a site's requests per hour and lists its busiest pages and visitors, from the end of its access log."},
	"site.logs":            {EffectRead, "Shows the last lines of a site's access or error log."},
	"traffic.summary":      {EffectRead, "Adds up the last 24 hours of requests of all sites, for the dashboard."},
	"db.adminer.start":     {EffectChange, "Starts Adminer for one database for half an hour: a temporary database user that reaches only that database, a secret key, and a sandbox that can reach nothing but the local database server."},
	"db.adminer.stop":      {EffectChange, "Ends an Adminer session: stops it and removes its temporary database user."},
	"repo.sury.enable":     {EffectChange, "Adds the Sury package repository (third party, for several PHP versions) with its built-in signing key, at low priority."},
	"repo.sury.disable":    {EffectChange, "Removes the Sury package repository and its key."},
	"repo.mongodb.enable":  {EffectChange, "Adds MongoDB's own package repository (third party, the only source of MongoDB) with its built-in signing key, checked against its compiled-in fingerprint, at low priority. Refused on releases and machines the vendor does not build for."},
	"repo.mongodb.disable": {EffectChange, "Removes MongoDB's package repository and its key."},
	"component.install":    {EffectChange, "Installs one package set from the distribution repositories, in a sandboxed unit."},
	"component.remove":     {EffectDestructive, "Removes one package set."},
	"site.list":            {EffectRead, "Lists the sites the panel manages."},
	"site.add":             {EffectChange, "Creates a site: folder, system user, web server config and, for PHP, a pool."},
	"site.remove":          {EffectDestructive, "Removes a site: its web server config, services, processes, SFTP accounts, Redis user and the Let's Encrypt certificate certbot got for it (certbot delete). Its folder, system user and logs are kept, unless delete_files is set: then the folder (never following a link), the folders set aside for it, its system user and group, its log files and its page cache are deleted too. Backups and databases are never deleted."},
	"site.options":         {EffectChange, "Changes a site's isolation, command execution and outgoing network policy."},
	"site.codemode":        {EffectChange, "Makes WordPress code read-only or writable for the site."},
	"site.scan":            {EffectRead, "Scans a site's files for known malware patterns (and ClamAV if installed)."},
	"site.isolate":         {EffectChange, "Takes a site offline and cuts its network after an incident."},
	"site.unisolate":       {EffectChange, "Brings an isolated site back."},
	"db.list":              {EffectRead, "Lists databases the panel created."},
	"db.create":            {EffectChange, "Creates one database and its user with a random password."},
	"db.password":          {EffectChange, "Gives a database's user a new random password, shown once. The old password stops working."},
	"db.drop":              {EffectDestructive, "Drops one database the panel created, after typed confirmation."},
	"env.apply":            {EffectChange, "Writes a site's environment file and restarts its app."},
	"deploy.key":           {EffectChange, "Creates a read-only deploy key for a site."},
	"deploy.run":           {EffectChange, "Fetches a Git repository into a new release and switches the site to it. Nothing from the repository runs; a PHP site in release mode gets the same checks, links into data/ and check over HTTP as a build from CI."},
	"deploy.list":          {EffectRead, "Lists releases of a site."},
	"deploy.rollback":      {EffectChange, "Switches a site back to an earlier release (code only: a database is never rolled back)."},
	"app.status":           {EffectRead, "Reports whether a site's app service is running."},
	"app.restart":          {EffectChange, "Restarts a site's app service."},
	"app.logs":             {EffectRead, "Reads the last lines of a site's app log."},
	"tune.plan":            {EffectRead, "Shows the recommended database memory settings for this server."},
	"tune.apply":           {EffectChange, "Writes a database tuning file and restarts the database."},
	"wordpress.install":    {EffectChange, "Downloads WordPress from wordpress.org, verifies it and installs it for a site."},
	"wordpress.update":     {EffectChange, "Updates WordPress core after a backup, verified against wordpress.org."},
	"wordpress.verify":     {EffectRead, "Compares core files with the official checksums."},
	"wordpress.plugins":    {EffectRead, "Checks installed plugins against wordpress.org for newer versions."},
	"wordpress.rotate":     {EffectChange, "Replaces a WordPress site's salts and database password."},
	"backup.create":        {EffectChange, "Writes an encrypted backup of sites or one database."},
	"backup.list":          {EffectRead, "Lists backup files."},
	"backup.verify":        {EffectRead, "Decrypts a backup to check it is intact."},
	"backup.delete":        {EffectDestructive, "Deletes one backup file."},
	"backup.key":           {EffectRead, "Shows the backup recovery key."},
	"backup.restore":       {EffectDestructive, "Restores a site from a backup; the previous files are quarantined, not deleted."},
	"firewall.status":      {EffectRead, "Reads the firewall rules and state."},
	"firewall.add":         {EffectChange, "Adds a firewall rule (pending until confirmed)."},
	"firewall.remove":      {EffectChange, "Removes a firewall rule (pending until confirmed)."},
	"firewall.enable":      {EffectChange, "Turns the firewall on (pending until confirmed)."},
	"firewall.disable":     {EffectChange, "Turns the firewall off (pending until confirmed)."},
	"firewall.confirm":     {EffectChange, "Confirms a pending firewall change."},
	"firewall.cancel":      {EffectChange, "Cancels a pending firewall change."},
	"webserver.status":     {EffectRead, "Reports which web servers are installed and active."},
	"webserver.set":        {EffectChange, "Chooses the active web server and rewrites every site's config for it."},
	"tls.issue":            {EffectChange, "Gets a Let's Encrypt certificate for a site with certbot."},
	"deploy.autoset":       {EffectChange, "Turns automatic deployment on or off for a site, fixing the repository, branch and folder."},
	"deploy.auto":          {EffectChange, "Redeploys exactly what automatic deployment was set up for. Used by webhooks; takes no repository, branch or folder."},
	"deploy.autostatus":    {EffectRead, "Shows whether automatic deployment is on for a site."},
	"fm.list":              {EffectRead, "Lists a folder inside a PHP site's public folder or a static site's live release."},
	"fm.read":              {EffectRead, "Reads a text file (up to 256 KB) inside a PHP site's public folder or a static site's live release; can reveal secrets such as wp-config.php."},
	"fm.write":             {EffectChange, "Saves a text file inside a PHP site's public folder or a static site's live release, given to the site's user."},
	"fm.upload":            {EffectChange, "Stores a small file (up to 256 KB) inside a PHP site's public folder or a static site's live release."},
	"fm.mkdir":             {EffectChange, "Creates a folder inside a PHP site's public folder or a static site's live release."},
	"fm.delete":            {EffectDestructive, "Deletes a file or folder inside a PHP site's public folder or a static site's live release."},
	"fm.rename":            {EffectChange, "Renames or moves a file inside a PHP site's public folder or a static site's live release."},
	"docker.list":          {EffectRead, "Lists the containers the panel created."},
	"docker.run":           {EffectChange, "Starts a container from a public image with fixed limits: published on 127.0.0.1 only, no volumes, no privileges, memory capped."},
	"docker.op":            {EffectDestructive, "Starts, stops, restarts or removes one container the panel created."},
	"wp.read":              {EffectRead, "Reads a WordPress site through WP-CLI as the site's own user: version, plugins, themes, users, available updates."},
	"wp.change":            {EffectChange, "Activates, updates, installs or removes a plugin or theme, switches maintenance mode or search engine visibility, or resets a user's password, through WP-CLI as the site's own user."},
	"wp.login":             {EffectChange, "Prepares a one-time login link for a WordPress user: a hash stored in the site's database for two minutes, used once."},
	"wp.clone":             {EffectChange, "Copies a WordPress site the panel made to a new domain on this server: files, a new database with its own password and keys, and every address changed to the new domain. The original is only read. A staging copy is recorded as such, so it can later be pushed back (wp.push)."},
	"wp.snapshot":          {EffectChange, "Backs up a WordPress site's files and database as two encrypted backups, before a change."},
	"docker.images":        {EffectRead, "Lists images already on the server, or searches Docker Hub by name through the Docker daemon; nothing is pulled."},
	"docker.logs":          {EffectRead, "Reads the end of a container's log."},
	"crowdsec.status":      {EffectRead, "Shows whether CrowdSec and its firewall bouncer run and how many addresses are banned."},
	"pgrepl.primary":       {EffectChange, "Prepares PostgreSQL to feed one replica: streaming settings, a replication user with a random password, access for one private address over TLS, and a slot. Restarts PostgreSQL."},
	"pgrepl.replica":       {EffectDestructive, "Turns an empty PostgreSQL into a read-only replica of a primary by copying it (pg_basebackup over TLS). The old data folder is kept beside the new one."},
	"pgrepl.status":        {EffectRead, "Shows whether PostgreSQL is a primary or a replica and how far behind the replica is."},
	"pgrepl.promote":       {EffectChange, "Makes a replica a writable primary. The old primary must be rebuilt as a replica before it is used again."},
	"pgrepl.disable":       {EffectChange, "Removes the replication user, slot, address rule and settings from a primary."},
	"fm.copy":              {EffectChange, "Copies a file or folder inside a PHP or static site's folder (links are skipped)."},
	"fm.chmod":             {EffectChange, "Changes the permissions of a file or folder in a site's folder; never world-writable."},
	"fm.zip":               {EffectChange, "Packs files and folders of a site into a new .zip inside the site's folder."},
	"fm.extract":           {EffectChange, "Unpacks a .zip, .tar or .tar.gz into a folder of the site; unsafe names and links are skipped."},
	"fm.download":          {EffectRead, "Reads a site file in pieces so the browser can download it."},
	"vip.status":           {EffectRead, "Shows the floating-address setup and whether this server holds the address."},
	"vip.set":              {EffectChange, "Turns on or off a floating address shared with other servers, which follows the web server's health (Keepalived)."},
	"transfer.pack":        {EffectRead, "Packs a PHP or static site (and a WordPress site's database) into a temporary file for moving to another server."},
	"transfer.read":        {EffectRead, "Reads a piece of a pack this server made."},
	"transfer.write":       {EffectChange, "Receives a piece of a pack from another server, strictly in order."},
	"transfer.discard":     {EffectChange, "Removes a pack."},
	"transfer.import":      {EffectChange, "Builds a site on this server from a received pack; never replaces a site that exists."},
	"sitesync.pack":        {EffectRead, "Packs one site's files (optionally without uploads) for syncing to another server. The files are read as the site's own user in a sandboxed unit and checked and hashed on the way; the pack is a root-only temporary file."},
	"sitesync.read":        {EffectRead, "Reads a piece of a sync pack this server made."},
	"sitesync.write":       {EffectChange, "Receives a piece of a sync pack from another server, strictly in order, into a root-only temporary folder."},
	"sitesync.discard":     {EffectChange, "Removes a sync pack."},
	"sitesync.receive":     {EffectChange, "Unpacks a received sync pack into a new read-only release of this server's copy of a site (root-only folder, no links, no names that leave the folder, size limits), checks every file against the source's hashes, then switches the copy to it. Never touches a live site."},
	"sitesync.list":        {EffectRead, "Lists the site copies kept on this server and their releases."},
	"sitesync.drop":        {EffectDestructive, "Deletes this server's copy of one site, every release."},
	"pgrepl.probe":         {EffectRead, "Tries to open a TCP connection to PostgreSQL's port on one private address, to tell whether the primary answers from this server. Sends no data."},
	"site.wpcron":          {EffectChange, "Runs WordPress's scheduled tasks from a systemd timer instead of on page loads."},
	"update.check":         {EffectRead, "Asks the release page which version is newest. Downloads nothing."},
	"update.apply":         {EffectChange, "Installs a newer release after verifying its checksum and test-starting it; keeps the old program for rollback."},
	"update.rollback":      {EffectChange, "Goes back to the previous program and restarts."},
	"permissions.list":     {EffectRead, "Lists everything the agent can do (this page)."},
	"hardening.check":      {EffectRead, "Reads SSH, firewall, update and backup state and gives advice. Changes nothing."},
}

// PermissionEntry is one row of the permission review.
type PermissionEntry struct {
	Action    string `json:"action"`
	Role      string `json:"role"`
	Sensitive bool   `json:"sensitive"`
	Effect    string `json:"effect"`
	Text      string `json:"text"`
}

// registryFn is set by init so the list can describe the registry that contains it.
var registryFn func() *Registry

func init() { registryFn = Default }

// Permissions describes every registered action.
func Permissions(r *Registry) []PermissionEntry {
	names := r.Names()
	sort.Strings(names)
	out := make([]PermissionEntry, 0, len(names))
	for _, n := range names {
		d, _ := r.Get(n)
		doc := permissionDocs[n]
		out = append(out, PermissionEntry{Action: n, Role: string(d.MinRole), Sensitive: d.Sensitive, Effect: doc.Effect, Text: doc.Text})
	}
	return out
}

// PermissionsList is what the security page shows.
var PermissionsList = &Def{
	Name: "permissions.list", MinRole: RoleAdmin, Timeout: 10 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		return map[string]any{"actions": Permissions(registryFn()), "reauth_seconds": int(ReauthWindow.Seconds())}, nil
	},
}
