/**
 * English copy for delegation activity, artifacts, and the status channel.
 *
 * Its own module for the same reason the settings and Graph dictionaries have
 * one: a surface's copy grows here instead of pushing `lib/locales/*.ts` past
 * the `lib/` line budget (scripts/check-file-sizes.mjs).
 */
export const activityEn: Record<string, string> = {
  "activity.delegatedHeroes": "Delegated heroes",
  "activity.activeCount": "{count} active",
  "activity.settled": "settled",
  "activity.loading": "Loading delegated activity…",
  "activity.preparing": "Preparing delegated runs…",
  "activity.none": "No delegated runs were recorded.",
  "activity.unavailable": "Delegation activity unavailable",
  "activity.retryAria": "Retry delegation activity",
  "activity.retry": "Retry",
  "activity.inProgress": "Delegation in progress",
  "activity.retryBudget": "Retry budget increase awaits approval",
  "activity.approveAria": "Approve retry budget",
  "activity.approve": "Approve",
  "activity.rejectAria": "Reject retry budget",
  "activity.reject": "Reject",
  "artifact.unavailable": "Preview unavailable",
  "artifact.loading": "Loading preview...",
  "artifact.truncated": "Preview truncated",
  "artifact.worksheet": "Worksheet",
  "delegation.reused": "Reused",
  "delegation.retryAria": "Retry {name}",
  "delegation.retryTitle": "Retry this delegated task",
  "delegation.details": "Details",
  "delegation.created": "Created:",
  "delegation.reply": "Reply to delegated task",
  "delegation.privateFollowUp": "Private follow-up",
  "delegation.close": "Close",
  "status.noSession": "No session selected",
  "model.select": "Select a model",
};
