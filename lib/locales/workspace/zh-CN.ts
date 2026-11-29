/**
 * Simplified Chinese copy for the workspace chrome.
 *
 * Its own module for the same reason the settings and Graph dictionaries have
 * one: a surface's copy grows here instead of pushing `lib/locales/*.ts` past
 * the `lib/` line budget (scripts/check-file-sizes.mjs).
 */
export const workspaceZhCN: Record<string, string> = {
  "fileTree.title": "文件",
  "fileTree.noProject": "未选择项目",
  "fileTree.newFile": "新建文件",
  "fileTree.newFolder": "新建文件夹",
  "fileTree.filter": "筛选文件",
  "fileTree.filterPlaceholder": "筛选文件...",
  "fileTree.selectProject": "选择一个项目即可浏览文件。",
  "fileTree.workspaceAria": "工作区文件",
  "fileTree.previewAria": "在浮动窗口中预览 {name}",
  "fileTree.previewTitle": "打开浮动预览",
  "fileTree.open": "打开",
  "fileTree.openToSide": "在侧边打开",
  "fileTree.openFloating": "在浮动窗口中打开",
  "fileTree.download": "下载文件",
  "fileTree.downloadAria": "下载 {name}",
  "fileTree.loadingPreview": "正在加载预览...",
  "fileTree.closePreview": "关闭预览",
  "fileTree.resizePreview": "调整预览大小",
  "tabs.workspaceAria": "工作区面板标签",
  "tabs.close": "关闭",
  "tabs.closeAria": "关闭 {label}",
  "branch.choose": "选择对话分支",
  "branch.menuAria": "对话分支",
  "branch.loading": "加载中",
  "message.roleLabel": "角色",
  "message.imageDescription": "图像描述",
  "message.imageSize": "图像 {width}×{height}",
  "topbar.renameSession": "重命名会话",
  "sidebar.workspaceAria": "工作区",
  "graph.task.advanced": "高级",
  "fileViewer.unsupported": "无法预览 {mime}。",
  "fileTree.rename": "重命名",
  "fileTree.delete": "删除",
  "fileTree.copyPath": "复制路径",
  "fileTree.error.nameSegment": "名称不能包含斜杠，也不能是 . 或 ..",
  "fileTree.deleteConfirm.title": "删除 {name}？",
  "fileTree.deleteConfirm.dirDescription": "目录及其中的所有内容将被删除，没有回收站。",
  "fileTree.deleteConfirm.fileDescription": "文件将被删除，没有回收站。",
  "fileTree.deleteConfirm.confirm": "删除",
};
