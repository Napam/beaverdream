package handlers

import (
	"log/slog"
	"net/http"

	"github.com/Napam/beaverdream/lib/registry"
	"github.com/Napam/beaverdream/lib/webmaster"
	"github.com/Napam/beaverdream/lib/webmaster/skills"
	"github.com/Napam/beaverdream/web/pages"
)

// AdminHome shows the world list, the admin's landing page.
func (a *App) AdminHome(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminWorlds, "", "")
}

// AdminInvites shows the invite list and the create form. Creating an invite
// POSTs to the same path.
func (a *App) AdminInvites(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminInvites, "", "")
}

// AdminAccounts shows the accounts and their disable buttons.
func (a *App) AdminAccounts(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminAccounts, "", "")
}

// AdminModel shows the skills and tools the webmaster can load and call.
func (a *App) AdminModel(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminModel, "", "")
}

// AdminSettings shows the settings an admin can change.
func (a *App) AdminSettings(w http.ResponseWriter, r *http.Request) {
	a.renderAdmin(w, r, pages.AdminSettings, "", "")
}

func (a *App) renderAdmin(w http.ResponseWriter, r *http.Request, section, message, token string) {
	view, ok := a.adminView(r, section, message, "", token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	a.renderApp(w, r, pages.AppAdmin(view))
}

func (a *App) renderAdminWith(
	w http.ResponseWriter,
	r *http.Request,
	section string,
	extra pages.AppView,
) {
	view, ok := a.adminView(
		r, section, "", extra.NewPasswordResetLink, extra.NewAPIToken,
	)
	if !ok {
		http.NotFound(w, r)
		return
	}
	view.NewPasswordResetFor = extra.NewPasswordResetFor
	a.renderApp(w, r, pages.AppAdmin(view))
}

func (a *App) adminView(
	r *http.Request,
	section, message, resetLink, token string,
) (pages.AppView, bool) {
	p := principalFrom(r)
	if p == nil {
		return pages.AppView{}, false
	}
	view := pages.AppView{
		Name:                 p.DisplayName,
		Admin:                p.Admin,
		CSRF:                 p.CSRFToken,
		AdminSection:         section,
		Error:                message,
		NewPasswordResetLink: resetLink,
		NewAPIToken:          token,
	}
	worldRows, err := a.reg.ListWorlds(r.Context())
	if err != nil {
		a.logger.Error("Failed to list worlds", slog.Any("error", err))
	}
	invites, err := a.reg.ListInvites(r.Context(), p.IdentityID)
	if err != nil {
		a.logger.Error("Failed to list invites", slog.Any("error", err))
	}
	origin := appOrigin(r, a.cfg.Config)
	for _, invite := range invites {
		link := ""
		if invite.Code != "" {
			link = origin + pages.InvitePath(invite.Code)
		}
		view.Invites = append(view.Invites, pages.AppInviteRow{
			ID:        invite.ID,
			Link:      link,
			Label:     invite.Label,
			MaxUses:   invite.MaxUses,
			Uses:      invite.Uses,
			ExpiresAt: invite.ExpiresAt,
			Revoked:   invite.RevokedAt != nil,
			CreatedAt: invite.CreatedAt,
		})
	}
	identities, err := a.reg.ListIdentities(r.Context(), p.IdentityID)
	if err != nil {
		a.logger.Error("Failed to list identities", slog.Any("error", err))
	}
	for _, identity := range identities {
		view.Identities = append(view.Identities, pages.AppIdentity{
			ID:          identity.ID,
			DisplayName: identity.DisplayName,
			Username:    identity.Username,
			Disabled:    identity.Disabled(),
			Admin:       identity.Admin,
			SystemAdmin: identity.ID == registry.SystemAdminID,
			CreatedAt:   identity.CreatedAt,
		})
	}
	creators := make(map[string]registry.Identity, len(identities))
	for _, identity := range identities {
		creators[identity.ID] = identity
	}
	for _, world := range worldRows {
		row := appWorld(world, r, a.cfg.Config)
		creator := creators[world.CreatedBy]
		row.CreatorName, row.CreatorUsername = creator.DisplayName, creator.Username
		view.Worlds = append(view.Worlds, row)
	}
	view.Worlds = a.attachWorldHealth(r.Context(), view.Worlds)
	view.WorldCreationOpen, err = a.reg.WorldCreationOpen(r.Context())
	view.WorldCreationKnown = err == nil
	if err != nil {
		a.logger.Error("Failed to read world creation", slog.Any("error", err))
	}
	if section == pages.AdminSettings {
		limits, fromSetting := effectiveLimits(r.Context(), a.reg, a.cfg.Config, a.logger)
		view.Limits = pages.AppLimits{
			CompactTokens: limits.CompactTokens,
			DefaultTokens: a.cfg.Config.defaultCompactTokens(),
			FromSetting:   fromSetting,
			PageBytes:     limits.PageBytes,
			LogRunes:      limits.LogRunes,
			MinTokens:     registry.MinCompactAfterTokens,
			MaxTokens:     registry.MaxCompactAfterTokens,
		}
		a.fillSettingsView(r, &view)
	}
	if section == pages.AdminModel {
		if runner := a.newRunner(); runner != nil {
			view.ModelName = runner.Model()
		}
		for _, skill := range skills.All {
			view.Skills = append(view.Skills, pages.AppSkill{
				Name:    skill.Name,
				Summary: skill.Summary,
				Body:    skill.Body,
			})
		}
		for _, tool := range webmaster.Tools() {
			view.Tools = append(view.Tools, pages.AppTool{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  tool.Parameters,
			})
		}
	}
	return view, true
}
