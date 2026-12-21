import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const script = readFileSync(new URL("../packaging/windows/NexTerm.nsi", import.meta.url), "utf8");

// Returns the LogicLib conditions enclosing each line that matches pattern.
function enclosingConditions(pattern) {
  const stack = [];
  const matches = [];
  for (const raw of script.split(/\r?\n/)) {
    const line = raw.trim();
    if (line.startsWith(";") || line.startsWith("#")) continue;
    if (/^\$\{(If|IfNot|Unless)\}/.test(line)) {
      stack.push(line);
    } else if (/^\$\{EndIf\}/.test(line)) {
      stack.pop();
    } else if (pattern.test(line)) {
      matches.push([...stack]);
    }
  }
  return matches;
}

test("silent installs (in-app updates) never recreate the desktop shortcut", () => {
  assert.match(script, /^!include "LogicLib\.nsh"/m);
  const shortcuts = enclosingConditions(/^CreateShortcut\s+"\$DESKTOP\\/i);
  assert.ok(shortcuts.length > 0, "installer no longer creates a desktop shortcut");
  for (const conditions of shortcuts) {
    assert.ok(
      conditions.some((condition) => /^\$\{IfNot\}\s+\$\{Silent\}$/.test(condition)),
      `desktop shortcut is created outside \${IfNot} \${Silent}: ${JSON.stringify(conditions)}`,
    );
  }
});

test("the uninstaller deletes user data only on an explicit, non-silent choice", () => {
  const deletions = enclosingConditions(/^RMDir\s+\/r\s+"\$(PROFILE|LOCALAPPDATA|APPDATA)\\/i);
  assert.ok(deletions.length > 0, "uninstaller no longer offers to delete user data");
  for (const conditions of deletions) {
    assert.deepEqual(conditions, ['${If} $DeleteUserData == "1"'], `user data is deleted outside the opt-in: ${JSON.stringify(conditions)}`);
  }
  // %LOCALAPPDATA%\NexTerm is also the device agent's data directory.
  assert.doesNotMatch(script, /RMDir\s+\/r\s+"\$LOCALAPPDATA\\NexTerm"/i);
  const choices = enclosingConditions(/^StrCpy\s+\$DeleteUserData\s+"1"$/);
  assert.equal(choices.length, 1);
  assert.deepEqual(choices[0], ["${IfNot} ${Silent}"]);
  assert.match(script, /MessageBox MB_YESNO\|MB_ICONQUESTION\|MB_DEFBUTTON2 .* \/SD IDNO IDNO keep_user_data/);
});
