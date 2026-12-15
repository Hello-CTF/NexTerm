import { useUi } from "../../app/store";
import {
  ALL_PROJECTS,
  UNGROUPED_PROJECT,
  projectFocusForGroup,
  projectGroupId,
  topLevelProjects,
} from "../../app/projectFocus";
import type { AssetGroup } from "../../ipc/commands";
import { Select } from "../../ui/Select";
import { t } from "../../i18n";

export function ProjectSelector({ groups }: { groups: readonly AssetGroup[] }) {
  const activeProject = useUi((state) => state.activeProject);
  const setActiveProject = useUi((state) => state.setActiveProject);
  const projects = topLevelProjects(groups);
  const selectedGroup = projectGroupId(activeProject);
  const selectedMissing = selectedGroup !== null && !projects.some((group) => group.id === selectedGroup);

  return (
    <div className="flex min-w-0 items-center px-2 pb-2">
      <Select
        className="min-w-0 flex-1"
        triggerClassName="nx-input nx-select-trigger h-[30px] text-xs"
        ariaLabel={t("Project filter")}
        title={t("Only filters what is shown for the current device; other projects are not disconnected")}
        value={activeProject}
        options={[
          { value: ALL_PROJECTS, label: t("All") },
          { value: UNGROUPED_PROJECT, label: t("Ungrouped") },
          ...projects.map((group) => ({ value: projectFocusForGroup(group.id), label: group.name })),
          ...(selectedMissing ? [{ value: activeProject, label: t("Current project (unavailable)") }] : []),
        ]}
        onChange={(value) => setActiveProject(value as typeof activeProject)}
      />
    </div>
  );
}
