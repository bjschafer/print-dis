package core

// EmailsRequester reports whether the requester is emailed when actor moves
// one of their requests from `from` to `to`: on ready ("come and get it")
// and needs info ("I have a question"). Nobody is emailed about their own
// change, and someone without an email address cannot be.
func EmailsRequester(actor, requester *User, from, to Status) bool {
	if actor == nil || requester == nil || from == to || !hasEmail(requester) || actor.ID == requester.ID {
		return false
	}
	return to == StatusReady || to == StatusNeedsInfo
}

// EmailsAdminsAnswered reports whether the admins are emailed when actor
// moves r from `from` to `to`: when a requester sends their own request
// from needs info back to requested ("I've answered"). An admin doing it
// to someone else's request already knows.
func EmailsAdminsAnswered(actor *User, r *Request, from, to Status) bool {
	return actor != nil && r != nil && r.RequesterID == actor.ID && from == StatusNeedsInfo && to == StatusRequested
}

// AdminRecipients are the people emailed about something actor did (filed
// a request, answered a question): every admin with an email address
// except actor.
func AdminRecipients(actor *User, users []User) []User {
	var out []User
	for _, u := range users {
		if u.IsAdmin && hasEmail(&u) && (actor == nil || u.ID != actor.ID) {
			out = append(out, u)
		}
	}
	return out
}

func hasEmail(u *User) bool { return u.Email != nil && *u.Email != "" }
