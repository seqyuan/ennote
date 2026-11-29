/**
 * English copy for the workspace chrome: the file tree, the file viewer, the
 * floating preview, and the panel tabs.
 *
 * Its own module for the same reason the settings and Graph dictionaries have
 * one: a surface's copy grows here instead of pushing `lib/locales/*.ts` past
 * the `lib/` line budget (scripts/check-file-sizes.mjs).
 */
export const workspaceEn: Record<string, string> = {
  "fileTree.title": "Files",
  "fileTree.noProject": "No project selected",
  "fileTree.newFile": "New file",
  "fileTree.newFolder": "New folder",
  "fileTree.approveConfig": "Approve workspace config",
  "fileTree.approvedDigest": "Approved · {digest}",
  "fileTree.approveFailed": "Could not approve the workspace config.",
  "fileTree.filter": "Filter files",
  "fileTree.filterPlaceholder": "Filter files...",
  "fileTree.selectProject": "Select a project to browse files.",
  "fileTree.workspaceAria": "Workspace files",
  "fileTree.previewAria": "Preview {name} in a floating window",
  "fileTree.previewTitle": "Open floating preview",
  "fileTree.open": "Open",
  "fileTree.openToSide": "Open to the side",
  "fileTree.openFloating": "Open in floating window",
  "fileTree.download": "Download file",
  "fileTree.downloadAria": "Download {name}",
  "fileTree.loadingPreview": "Loading preview...",
  "fileTree.closePreview": "Close preview",
  "fileTree.resizePreview": "Resize preview",
  "tabs.workspaceAria": "Workspace panel tabs",
  "tabs.close": "Close",
  "tabs.closeAria": "Close {label}",
  "branch.choose": "Choose conversation branch",
  "branch.menuAria": "Conversation branches",
  "branch.loading": "Loading",
  "message.roleLabel": "Role",
  "message.imageDescription": "Image description",
  "message.imageSize": "Image {width}×{height}",
  "topbar.renameSession": "Rename session",
  "sidebar.workspaceAria": "Workspace",
  "graph.task.advanced": "Advanced",
  "fileViewer.unsupported": "Preview is not available for {mime}.",
  "fileTree.rename": "Rename",
  "fileTree.delete": "Delete",
  "fileTree.copyPath": "Copy path",
  "fileTree.error.nameSegment": "A name cannot contain a slash or be . or ..",
  "fileTree.deleteConfirm.title": "Delete {name}?",
  "fileTree.deleteConfirm.dirDescription": "The directory and everything inside it is deleted. There is no trash.",
  "fileTree.deleteConfirm.fileDescription": "The file is deleted. There is no trash.",
  "fileTree.deleteConfirm.confirm": "Delete",
};
