import { ask } from "../../ui/dialogs";
import { assetApi, type Asset } from "../../ipc/commands";
import { useUi } from "../../app/store";
import { withoutInventoryMetadata } from "./inventory";
import { t } from "../../i18n";

export async function cloneAsset(a: Asset): Promise<Asset | null> {
  // The confirmation is account-scoped: a late resolve after an account switch must not
  // create the clone under the new account.
  const epoch = useUi.getState().accountEpoch;
  const ok = await ask(
    t("Clone \"{name}\"?\n\nThis creates a separate asset \"{name2} copy\" that shares the original asset's credential reference and private key path; credential content is not copied.", { name: a.name, name2: a.name }),
    { title: t("Clone asset"), kind: "info" },
  );
  if (!ok || useUi.getState().accountEpoch !== epoch) return null;
  return assetApi.create({
    kind: a.kind,
    name: t("{name} copy", { name: a.name }),
    groupId: a.groupId,
    host: a.host,
    port: a.port,
    username: a.username,
    authKind: a.authKind,
    keyPath: a.keyPath,
    credId: a.credId,
    options: withoutInventoryMetadata(a.options),
    tags: a.tags,
    note: a.note,
  });
}
