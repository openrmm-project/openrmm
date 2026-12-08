package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

// proposeCheckFailureTask proposes a task that runs on the device where one
// of its checks fails (#350). It has no targets of its own, and like every
// proposal it is created switched off: nothing runs until a person reviews
// and enables it.
func proposeCheckFailureTask(ctx context.Context, tc ToolContext, agentID, policyID string, in proposedTaskArgs) (any, error) {
	if strings.TrimSpace(agentID) != "" || strings.TrimSpace(policyID) != "" {
		return nil, errors.New("a task that runs on check failure has no targets of its own; leave out agent_id and policy_id, it runs where its checks fail")
	}
	t, err := in.task(tc)
	if err != nil {
		return nil, err
	}
	if err := tc.requireTriggerChecks(ctx, t.TriggerCheckIDs); err != nil {
		return nil, err
	}
	out, err := tc.Store.CreateTask(ctx, t)
	if err != nil {
		return nil, err
	}
	return proposalResult("task", out.ID, out.Name, "the devices where its checks fail")
}

// requireTriggerChecks applies the console's rule for linking a task to
// checks: the user may see checks, each one exists and runs on the device
// (not a server rule), and the user may change it, which for a restricted
// user means it applies only to devices in their scope.
func (tc ToolContext) requireTriggerChecks(ctx context.Context, ids []string) error {
	if !tc.hasPermission(models.PermChecksView) {
		return fmt.Errorf("missing permission: %s", models.PermChecksView)
	}
	for _, id := range ids {
		c, err := tc.Store.GetCheck(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("check %s not found", id)
		}
		if err != nil {
			return err
		}
		if models.IsServerRule(c.Type) {
			return fmt.Errorf("a task cannot run for the server rule %q; it runs only for checks that run on the device", c.Name)
		}
		if tc.ScopeUserID == "" {
			continue
		}
		visible, all := false, len(c.Attachments) > 0
		for _, a := range c.Attachments {
			if a.AgentID != nil && tc.allows(ctx, *a.AgentID) {
				visible = true
				continue
			}
			all = false
			if a.PolicyID != nil && !visible {
				ok, err := tc.Store.PolicyAllowedForUser(ctx, tc.ScopeUserID, *a.PolicyID)
				if err != nil {
					return err
				}
				visible = ok
			}
		}
		if !visible {
			return fmt.Errorf("check %s not found", id)
		}
		if !all {
			return fmt.Errorf("the check %q applies outside the user's scope or through a policy; only an unrestricted administrator may run a task for it", c.Name)
		}
	}
	return nil
}
