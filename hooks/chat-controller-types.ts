import type { PendingImage, TextAttachment } from "@/components/Composer";
import type { ModelProfile, ProviderProfile, HeroSummary } from "@/components/settings/types";
import type { ApprovalDecision, QuestionAnswer, ToolApprovalRequest } from "@/lib/approval";
import type { ConversationNode } from "@/lib/chat-messages";
import type { PermissionMode, ThinkingEffort } from "@/lib/permission-mode";
import type { components } from "@/lib/worker-api.gen";

type SessionBranch = components["schemas"]["SessionBranch"];
type RunRecovery = components["schemas"]["RunRecovery"];
export type SessionContextUsage = components["schemas"]["SessionContextUsage"];
export type SessionStats = components["schemas"]["SessionStats"];

export type HistoryView = {
  sessionId: string | null;
  activeBranchId?: string;
  activeLeafMessageId?: string;
  messages: ConversationNode[];
  loading: boolean;
  loadingOlder: boolean;
  error: string | null;
  /**
   * Why the change feed is not delivering, and whether it is retrying. A loaded
   * transcript survives a dead feed, so this is a notice rather than the blocking
   * `error`: the reader needs to know whether what they are looking at will keep
   * up or is frozen at the moment the feed stopped.
   */
  streamError: string | null;
  streamRetrying: boolean;
  hasMore: boolean;
  loadOlder: () => Promise<boolean>;
};

export type RunUsage = {
  uncachedInputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  outputTokens: number;
  reasoningTokens: number;
};

export type RunView = {
  activeRun: string | null;
  /**
   * Run the inspector panel opens. The active Run while one is running,
   * otherwise the newest Run the timeline knows about, so the frozen record
   * stays readable after a Run settles.
   */
  inspectorRunId: string | null;
  activeRunStatus?: string;
  /** startedAt when the run has entered running, otherwise createdAt. */
  startedAt?: string | null;
  status: string;
  usage: RunUsage | null;
  contextUsage: SessionContextUsage | null;
  stats: SessionStats | null;
  compacting: boolean;
  pendingApproval: ToolApprovalRequest | null;
  resolvingApproval: ApprovalDecision | null;
  decideApproval: (decision: ApprovalDecision) => void;
  answeringQuestion: boolean;
  answerQuestion: (answers: QuestionAnswer[]) => void;
  cancel: () => void;
  cancelFollowUp: (id: string) => Promise<boolean>;
  pendingFollowUps: { id: string; text: string }[];
  recovery: RunRecovery | null;
  retrying: boolean;
  retryRun: () => void;
  error: string | null;
  setError: (error: string | null) => void;
  clearError: () => void;
};

export type BranchView = {
  branches: SessionBranch[];
  activeBranchId?: string;
  loading: boolean;
  changing: boolean;
  error: string | null;
  createBranch: (messageId: string) => void;
  activateBranch: (branchId: string) => void;
};

export type ComposerView = {
  sessionId: string | null;
  activeLeafMessageId?: string;
  input: string;
  setInput: (value: string) => void;
  pendingImage: PendingImage | null;
  clearPendingImage: () => void;
  uploadImage: (file: File) => void;
  textAttachments: TextAttachment[];
  removeTextAttachment: (id: string) => void;
  attachFiles: (files: File[]) => void;
  models: ModelProfile[];
  providers: ProviderProfile[];
  selectedModelId: string | null;
  setSelectedModelId: (modelId: string) => void;
  thinkingEffort: ThinkingEffort;
  setThinkingEffort: (effort: ThinkingEffort) => void;
  heroes: HeroSummary[];
  selectedHeroId: string | null;
  setSelectedHeroId: (heroId: string | null) => void;
  permissionMode: PermissionMode;
  displayedPermissionMode: PermissionMode;
  permissionReady: boolean;
  setPermissionMode: (mode: PermissionMode) => void;
  compactSession: () => void;
  compaction: {
    open: boolean;
    instructions: string;
    busy: boolean;
    setInstructions: (value: string) => void;
    confirm: () => void;
    cancel: () => void;
  };
  promptPanel: {
    templates: { name: string; description: string; argumentHint: string; source: string; editable: boolean }[];
    heroes: { id: string; handle: string; name: string; description?: string }[];
    flows: { name: string; version?: number }[];
    /** Global Skills the turn may carry; role-free ones are selectable. */
    skills: { id: string; label: string; description?: string; heroBound: boolean; boundBy: string[] }[];
    /** A run is active: text-only paths cannot carry a Skill or graph pill. */
    oneShotLocked: boolean;
    /** Selected Skills and graph live in the hook: submit needs them. */
    pendingSkills: string[];
    pendingGraph: { name: string; version?: number } | null;
    toggleSkill: (id: string) => void;
    clearPendingGraph: () => void;
    show: boolean;
    onSelect: (name: string) => void;
    onHeroSelect: (heroId: string, handle: string) => void;
    onFlowSelect: (name: string, version?: number) => void;
    onClose: () => void;
    expanding: boolean;
    expandDiag: string | null;
  };
};

export type ChatActions = {
  submit: () => void;
  steer: () => void;
  steerText: (text: string) => Promise<boolean>;
  followUp: () => void;
};

export type ChatController = {
  history: HistoryView;
  run: RunView;
  branches: BranchView;
  composer: ComposerView;
  actions: ChatActions;
  error: string | null;
  clearError: () => void;
};
