package actions

import "context"

// forgetSiteState drops what the agent keeps under a site's name outside the
// site list, so a new site that is given the same name starts clean instead of
// inheriting it: the auto-deploy setting (a webhook could redeploy from the
// old repository), the deploy key (the new owner of the name would push with
// the old site's key), the scheduled tasks and the saved environment of the
// last push. Each part is best effort: one that cannot be dropped must not stop
// the removal, and what is left only ever matches the same domain.
//
// Kept on purpose, because the owner's data is not removed with a site:
// databases, backups, and (unless delete_files is set) the site's folder with
// its own files and release metadata. A Docker app's volume and key are also
// kept, and an install refuses to reuse them.
func forgetSiteState(ctx context.Context, env *Env, domain string) {
	autoDeployMu.Lock()
	if m, err := loadAutoDeploy(env); err == nil {
		if _, ok := m[domain]; ok {
			delete(m, domain)
			_ = saveAutoDeploy(env, m)
		}
	}
	autoDeployMu.Unlock()

	_ = env.Files.Remove(keysDir + "/" + domain)
	_ = env.Files.Remove(keysDir + "/" + domain + ".pub")
	_ = env.Files.Remove(stageEnvPrev(domain))
	_ = env.Files.Remove(stageEnvJournal(domain))

	removeCronJobs(ctx, env, domain)
}
