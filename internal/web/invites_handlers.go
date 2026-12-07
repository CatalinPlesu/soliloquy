package web

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skorokithakis/soliloquy/internal/auth"
	"github.com/skorokithakis/soliloquy/internal/db"
)

type inviteTreeRowView struct {
	Prefix   string
	Name     string
	Username string
	Joined   string
	Deleted  bool
	IsAdmin  bool
	IsYou    bool
	Disabled bool
}

// inviteLinkView is one row of the "your links" list. A link that admits one
// signup shows whether it was used, and by whom. A link with more than one use
// shows how many of its uses are taken, and when it expires, in State, and who
// used it in UsedByNames.
type inviteLinkView struct {
	Token       string
	Short       string
	URL         string
	State       string
	Used        bool
	UsedByName  string
	UsedByNames string
	Available   bool

	// daysLeft feeds the hint under the newest link.
	daysLeft int
	MaxUses  int
}

// Invite use counts and lifetimes a member may choose for a new link. The
// server accepts only these values.
var (
	inviteUseOptions = []int{1, 5, 25}
	inviteDayOptions = []int{1, 7, 30}
)

type invitesPageData struct {
	PageData
	Tree       []inviteTreeRowView
	Accounts   int
	Deleted    int
	Disabled   int
	NewestURL  string
	NewestUses int
	NewestDays int
	Links      []inviteLinkView
}

func (s *Server) handleInvitesPage(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)

	users, err := s.db.ListUsers(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	invites, err := s.db.ListInvites(r.Context(), user.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}

	now := s.now()
	links, newest := inviteLinkViews(invites, s.cfg.BaseURL, now)
	tree, accounts, deleted, disabled := inviteTreeRows(db.BuildInviteTree(users), user.ID)

	data := invitesPageData{
		PageData: s.pageData(r, "Invites"),
		Tree:     tree,
		Accounts: accounts,
		Deleted:  deleted,
		Disabled: disabled,
		Links:    links,
	}
	if newest != nil {
		data.NewestURL = newest.URL
		data.NewestUses = newest.MaxUses
		data.NewestDays = newest.daysLeft
	}
	s.render(w, "invites", data)
}

// inviteTreeRows flattens the invite tree into display rows with branch
// prefixes, and returns the summary counts.
func inviteTreeRows(nodes []*db.InviteNode, viewerID int64) ([]inviteTreeRowView, int, int, int) {
	var rows []inviteTreeRowView
	accounts := 0
	deleted := 0
	disabled := 0

	var walk func([]*db.InviteNode, string, int)
	walk = func(siblings []*db.InviteNode, prefix string, depth int) {
		for i, node := range siblings {
			last := i == len(siblings)-1
			branch := ""
			childPrefix := prefix
			if depth > 0 {
				if last {
					branch = "└── "
					childPrefix = prefix + "    "
				} else {
					branch = "├── "
					childPrefix = prefix + "│   "
				}
			}

			user := node.User
			isDeleted := user.DeletedAt != nil
			isDisabled := !isDeleted && user.DisabledAt != nil
			if isDeleted {
				deleted++
			} else {
				accounts++
			}
			if isDisabled {
				disabled++
			}

			rows = append(rows, inviteTreeRowView{
				Prefix:   prefix + branch,
				Name:     user.DisplayName(),
				Username: user.Username,
				Joined:   user.CreatedAt.Format("2006-01-02"),
				Deleted:  isDeleted,
				IsAdmin:  !isDeleted && user.IsAdmin,
				IsYou:    !isDeleted && user.ID == viewerID,
				Disabled: isDisabled,
			})
			walk(node.Children, childPrefix, depth+1)
		}
	}

	walk(nodes, "", 0)
	return rows, accounts, deleted, disabled
}

// inviteLinkViews prepares the "your links" rows and returns the newest link
// that can still be used, or nil when there is none. That is the link the
// "invite someone" panel shows at the top of the page.
func inviteLinkViews(invites []db.Invite, baseURL string, now time.Time) ([]inviteLinkView, *inviteLinkView) {
	views := make([]inviteLinkView, 0, len(invites))
	newest := -1

	for i, invite := range invites {
		view := inviteLinkView{
			Token:    invite.Token,
			Short:    "…/" + tokenSuffix(invite.Token, 8),
			URL:      baseURL + "/invite/" + invite.Token,
			MaxUses:  invite.MaxUses,
			daysLeft: int(math.Ceil(invite.ExpiresAt.Sub(now).Hours() / 24)),
		}

		names := inviteUseNames(invite.Uses)
		if invite.MaxUses == 1 && invite.UseCount == 1 {
			view.Used = true
			view.UsedByName = names[0]
		} else {
			view.State = inviteState(&invite, now)
			view.UsedByNames = strings.Join(names, ", ")
		}

		if invite.Active(now) {
			view.Available = true
			if newest == -1 {
				newest = i
			}
		}

		views = append(views, view)
	}

	if newest == -1 {
		return views, nil
	}
	return views, &views[newest]
}

// inviteState describes a link that still has uses left, has run out, has
// expired or was revoked, in the form "2/5 used · 3d left" or
// "2/5 used · revoked 2026-12-07". A link that admits one signup has no use
// count to show, so its state is the plain "unused · 7d left" or
// "expired 2026-12-07". Such a link is never shown as revoked, because a
// link with no uses is deleted rather than revoked.
func inviteState(invite *db.Invite, now time.Time) string {
	state := "unused"
	if invite.MaxUses > 1 {
		state = fmt.Sprintf("%d/%d used", invite.UseCount, invite.MaxUses)
	}

	if invite.RevokedAt != nil {
		return state + " · revoked " + invite.RevokedAt.Format("2006-01-02")
	}

	switch {
	case !now.Before(invite.ExpiresAt):
		if invite.MaxUses == 1 {
			return "expired " + invite.ExpiresAt.Format("2006-01-02")
		}
		return state + " · expired " + invite.ExpiresAt.Format("2006-01-02")
	case invite.UseCount < invite.MaxUses:
		return state + fmt.Sprintf(" · %dd left", int(math.Ceil(invite.ExpiresAt.Sub(now).Hours()/24)))
	default:
		return state
	}
}

// inviteUseNames lists who used a link, in signup order. Deleted accounts
// show as "[deleted user]", the same as everywhere else in the forum.
func inviteUseNames(uses []db.InviteUse) []string {
	names := make([]string, 0, len(uses))
	for _, use := range uses {
		if use.Deleted {
			names = append(names, "[deleted user]")
		} else {
			names = append(names, use.Username)
		}
	}
	return names
}

func tokenSuffix(token string, n int) string {
	if len(token) <= n {
		return token
	}
	return token[len(token)-n:]
}

// inviteOption reads one of the create form's selects. Only a value from
// options is accepted, so a hand-made request cannot ask for another limit.
func inviteOption(formValue string, options []int) (int, bool) {
	value, err := strconv.Atoi(formValue)
	if err != nil || !slices.Contains(options, value) {
		return 0, false
	}
	return value, true
}

func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	uses, ok := inviteOption(r.FormValue("uses"), inviteUseOptions)
	if !ok {
		http.Error(w, "Choose how many people may use the link.", http.StatusBadRequest)
		return
	}
	days, ok := inviteOption(r.FormValue("days"), inviteDayOptions)
	if !ok {
		http.Error(w, "Choose how many days the link lasts.", http.StatusBadRequest)
		return
	}

	token, err := auth.GenerateShortID()
	if err != nil {
		s.serverError(w, err)
		return
	}
	lifetime := time.Duration(days) * 24 * time.Hour
	if err := s.db.CreateInvite(r.Context(), token, &currentUser(r).ID, false, uses, lifetime, s.now()); err != nil {
		s.serverError(w, err)
		return
	}

	http.Redirect(w, r, "/invites", http.StatusSeeOther)
}

// handleRevokeInvite stops one of the current user's links. The query is bound
// to the creator, so nobody can revoke anyone else's link.
func (s *Server) handleRevokeInvite(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if err := s.db.RevokeInvite(r.Context(), r.PathValue("token"), user.ID, s.now()); err != nil {
		s.serverError(w, err)
		return
	}

	http.Redirect(w, r, "/invites", http.StatusSeeOther)
}
