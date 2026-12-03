package api

type GroupMembership struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Default bool   `json:"default"`
}

type Group struct {
	ID      string        `json:"id"`
	Members []GroupMember `json:"members"`
}

type GroupMember struct {
	TenantID string `json:"tenant_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

type CreateGroupRequest struct {
	ID string `json:"id"`
}

type SetGroupMemberRequest struct {
	Role string `json:"role"`
}
