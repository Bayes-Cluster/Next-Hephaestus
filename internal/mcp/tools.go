package mcp

import (
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// tokenScope states a tool's admission for API tokens: tokenUser keeps it for signed-in users,
// tokenRead admits it for any token, and tokenRest admits it for any token that may write.
// Admission is per tool and scope-independent, matching the REST route policies: an
// mcp-scoped token keeps every listed tool.
type tokenScope string

const (
	tokenUser tokenScope = ""
	tokenRead tokenScope = "read"
	tokenRest tokenScope = "rest"
)

// toolSpec drives every tool's annotations and its API-token admission. Registration panics on
// a missing row, so a new tool cannot skip the decision; the coverage test asserts every tool
// of both servers has one.
type toolSpec struct {
	readOnly    bool
	destructive bool
	idempotent  bool
	token       tokenScope
}

var toolTable = map[string]toolSpec{
	// Reads: idempotent because they change nothing, so a repeat lands in the same place.
	"list_groups":              {readOnly: true, idempotent: true, token: tokenRead},
	"get_quota":                {readOnly: true, idempotent: true, token: tokenRead},
	"get_billing_summary":      {readOnly: true, idempotent: true, token: tokenRead},
	"get_billing_ledger":       {readOnly: true, idempotent: true, token: tokenRead},
	"get_billing_usage":        {readOnly: true, idempotent: true, token: tokenRead},
	"list_events":              {readOnly: true, idempotent: true, token: tokenRead},
	"list_flavors":             {readOnly: true, idempotent: true, token: tokenRead},
	"list_images":              {readOnly: true, idempotent: true, token: tokenRead},
	"list_datasets":            {readOnly: true, idempotent: true, token: tokenRead},
	"list_jobs":                {readOnly: true, idempotent: true, token: tokenRead},
	"get_job":                  {readOnly: true, idempotent: true, token: tokenRead},
	"wait_for_job":             {readOnly: true, idempotent: true, token: tokenRead},
	"get_job_metrics":          {readOnly: true, idempotent: true, token: tokenRead},
	"get_job_training_metrics": {readOnly: true, idempotent: true, token: tokenRead},
	"get_job_logs":             {readOnly: true, idempotent: true, token: tokenRead},
	"whoami":                   {readOnly: true, idempotent: true, token: tokenRead},
	"list_workflows":           {readOnly: true, idempotent: true, token: tokenRead},
	"get_workflow":             {readOnly: true, idempotent: true, token: tokenRead},
	"wait_for_workflow":        {readOnly: true, idempotent: true, token: tokenRead},
	"get_workflow_logs":        {readOnly: true, idempotent: true, token: tokenRead},
	"list_devpods":             {readOnly: true, idempotent: true, token: tokenRead},
	"get_devpod":               {readOnly: true, idempotent: true, token: tokenRead},
	"wait_for_devpod":          {readOnly: true, idempotent: true, token: tokenRead},
	"get_devpod_logs":          {readOnly: true, idempotent: true, token: tokenRead},
	"get_devpod_metrics":       {readOnly: true, idempotent: true, token: tokenRead},
	"get_usage":                {readOnly: true, idempotent: true, token: tokenRead},
	"list_artifacts":           {readOnly: true, idempotent: true, token: tokenRead},
	"get_artifact":             {readOnly: true, idempotent: true, token: tokenRead},
	"get_export":               {readOnly: true, idempotent: true, token: tokenRead},
	"list_exports":             {readOnly: true, idempotent: true, token: tokenRead},
	"list_data":                {readOnly: true, idempotent: true, token: tokenRead},
	"data_usage":               {readOnly: true, idempotent: true, token: tokenRead},
	"list_volumes":             {readOnly: true, idempotent: true, token: tokenRead},
	"list_storage_classes":     {readOnly: true, idempotent: true, token: tokenRead},
	"get_group":                {readOnly: true, idempotent: true, token: tokenRead},
	"lookup_group_members":     {readOnly: true, idempotent: true, token: tokenRead},
	"list_storage_sources":     {readOnly: true, idempotent: true, token: tokenRead},
	// Admitted to tokens by deliberate policy (a reversal of the earlier user-only rule): an
	// automation token may run non-interactive commands in its DevPods and list secret
	// metadata. The interactive shell and the app proxy stay out of API tokens.
	"list_secrets":         {readOnly: true, idempotent: true, token: tokenRead},
	"list_git_credentials": {readOnly: true, idempotent: true, token: tokenRead},
	"exec_in_devpod":       {destructive: true, token: tokenRest},
	// Writes.
	"set_default_group":       {idempotent: true, token: tokenRest},
	"set_group_member":        {idempotent: true, token: tokenRest},
	"remove_group_member":     {destructive: true, token: tokenRest},
	"submit_job":              {token: tokenRest},
	"submit_workflow":         {token: tokenRest},
	"cancel_job":              {destructive: true, token: tokenRest},
	"cancel_workflow":         {destructive: true, token: tokenRest},
	"delete_workflow":         {destructive: true, token: tokenRest},
	"create_devpod":           {token: tokenRest},
	"delete_devpod":           {destructive: true, token: tokenRest},
	"stop_devpod":             {destructive: true, idempotent: true, token: tokenRest},
	"start_devpod":            {idempotent: true, token: tokenRest},
	"update_devpod":           {idempotent: true, token: tokenRest},
	"sync_devpod":             {token: tokenRest},
	"create_artifact":         {token: tokenRest},
	"update_artifact":         {idempotent: true, token: tokenRest},
	"delete_artifact":         {destructive: true, token: tokenRest},
	"new_artifact_version":    {token: tokenRest},
	"import_artifact":         {token: tokenRest},
	"publish_artifact":        {token: tokenRest},
	"save_job_artifact":       {idempotent: true, token: tokenRest},
	"retry_archive_recovery":  {token: tokenRest},
	"unpublish_artifact":      {destructive: true, token: tokenRest},
	"delete_artifact_version": {destructive: true, token: tokenRest},
	"export_data":             {token: tokenRest},
	"retry_export":            {token: tokenRest},
	"cancel_export":           {destructive: true, token: tokenRest},
	"delete_data":             {destructive: true, token: tokenRest},
	"create_volume":           {token: tokenRest},
	"resize_volume":           {idempotent: true, token: tokenRest},
	"delete_volume":           {destructive: true, token: tokenRest},
}

// toolAnnotations builds the annotations for a registered tool and panics when the tool has no
// row in the table.
func toolAnnotations(name string) *sdk.ToolAnnotations {
	spec, ok := toolTable[name]
	if !ok {
		panic("mcp: tool " + name + " has no row in the tool table")
	}
	return &sdk.ToolAnnotations{ReadOnlyHint: spec.readOnly, DestructiveHint: &spec.destructive, IdempotentHint: spec.idempotent}
}

// TokenAdmitted reports whether an API token may call the tool.
func TokenAdmitted(name string) bool {
	return toolTable[name].token != tokenUser
}

// HasRow reports whether the table carries the tool.
func HasRow(name string) bool {
	_, ok := toolTable[name]
	return ok
}
