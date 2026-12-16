"use client";

import { ConfirmHost } from "@/components/ui/confirm";
import { ProjectCreateDialog } from "./ProjectCreateDialog";
import { useWorkspace } from "./WorkspaceProvider";

/**
 * Shell-level dialogs: the global confirm host and "new project". Split out
 * of AppShell so the shell stays under the 500-line size guard. The
 * open/close state of the project dialog is owned by WorkspaceProvider, so
 * the component reads it from there instead of taking a bag of hook internals.
 */
export function AppShellDialogs() {
  const { createProjectOpen, createProjectBusy, confirmCreateProject, cancelCreateProject } = useWorkspace();

  return (
    <>
      <ConfirmHost />

      {createProjectOpen && (
        <ProjectCreateDialog
          busy={createProjectBusy}
          onCreate={confirmCreateProject}
          onClose={cancelCreateProject}
        />
      )}
    </>
  );
}