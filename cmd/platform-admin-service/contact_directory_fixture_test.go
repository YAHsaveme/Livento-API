package main

import "context"

// maskedDirectoryRepo returns directory rows built from raw contact values
// through the production projection (applyContact), exactly as the repository
// scan does, so the handler test proves what reaches JSON.
type maskedDirectoryRepo struct{ *stubRepository }

func (s *maskedDirectoryRepo) AdminUsers(c context.Context, q businessQuery) (AdminUsersResult, error) {
	phone := revealPhone
	first := AdminCustomer{ID: revealCustomer, Workspaces: []CustomerWorkspace{}}
	first.applyContact(revealEmail, &phone)
	second := AdminCustomer{ID: operatorSubject, Workspaces: []CustomerWorkspace{}}
	second.applyContact("b@example-mail.test", nil)
	return AdminUsersResult{Items: []AdminCustomer{first, second}, Total: 2, Limit: q.Limit, Offset: q.Offset}, s.businessRead(c, "users", q)
}
