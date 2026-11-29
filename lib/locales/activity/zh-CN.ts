/**
 * Simplified Chinese copy for delegation activity, artifacts, and the status
 * channel.
 *
 * Its own module for the same reason the settings and Graph dictionaries have
 * one: a surface's copy grows here instead of pushing `lib/locales/*.ts` past
 * the `lib/` line budget (scripts/check-file-sizes.mjs).
 */
export const activityZhCN: Record<string, string> = {
  "activity.delegatedHeroes": "被委派的 Hero",
  "activity.activeCount": "{count} 个进行中",
  "activity.settled": "已结束",
  "activity.loading": "正在加载委派活动…",
  "activity.preparing": "正在准备委派运行…",
  "activity.none": "没有记录到被委派的运行。",
  "activity.unavailable": "委派活动不可用",
  "activity.retryAria": "重试委派活动",
  "activity.retry": "重试",
  "activity.inProgress": "委派进行中",
  "activity.retryBudget": "重试预算增加等待审批",
  "activity.approveAria": "批准重试预算",
  "activity.approve": "批准",
  "activity.rejectAria": "拒绝重试预算",
  "activity.reject": "拒绝",
  "artifact.unavailable": "预览不可用",
  "artifact.loading": "正在加载预览...",
  "artifact.truncated": "预览已截断",
  "artifact.worksheet": "工作表",
  "delegation.reused": "已复用",
  "delegation.retryAria": "重试 {name}",
  "delegation.retryTitle": "重试该委派任务",
  "delegation.details": "详情",
  "delegation.created": "创建于：",
  "delegation.reply": "回复委派任务",
  "delegation.privateFollowUp": "私下追问",
  "delegation.close": "关闭",
  "status.noSession": "未选择会话",
  "model.select": "选择模型",
};
