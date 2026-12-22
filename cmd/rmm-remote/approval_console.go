//go:build windows || (darwin && cgo)

package main

func promptEndUserApproval(req approvalRequest) string {
	decision, approver := approveForConsoleUser(req, showApprovalPrompt, screenUser)
	approverScreen = approver
	return decision
}
