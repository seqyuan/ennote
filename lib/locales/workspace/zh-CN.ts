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
  "branch.choose": "\u9009\u62e9\u5bf9\u8bdd\u5206\u652f",
  "branch.menuAria": "\u5bf9\u8bdd\u5206\u652f",
  "branch.loading": "\u52a0\u8f7d\u4e2d",
  "message.roleLabel": "\u89d2\u8272",
  "message.imageDescription": "\u56fe\u50cf\u63cf\u8ff0",
  "message.imageSize": "\u56fe\u50cf {width}\u00d7{height}",
  "topbar.renameSession": "\u91cd\u547d\u540d\u4f1a\u8bdd",
  "sidebar.workspaceAria": "\u5de5\u4f5c\u533a",
  "graph.task.advanced": "\u9ad8\u7ea7",
};
