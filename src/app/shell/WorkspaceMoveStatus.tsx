import { useEffect, useRef, useState } from "react";
import { useUi, type Workspace } from "../store";
import { t } from "../../i18n";

// WorkspaceMoveStatus reads out where a moved workspace is now; only the move itself says so, not a later change of the list.
export function WorkspaceMoveStatus({ visibleWorkspaces }: { visibleWorkspaces: Workspace[] }) {
  const moved = useUi((s) => s.movedWorkspace);
  const announced = useRef(moved);
  const [text, setText] = useState("");
  useEffect(() => {
    if (!moved || moved === announced.current) return;
    announced.current = moved;
    const index = visibleWorkspaces.findIndex((workspace) => workspace.id === moved.id);
    if (index < 0) return;
    setText(t("{title}: position {position} of {total}", { title: visibleWorkspaces[index]!.title, position: index + 1, total: visibleWorkspaces.length }));
  }, [moved, visibleWorkspaces]);
  return <span role="status" className="nx-sr-only">{text}</span>;
}
