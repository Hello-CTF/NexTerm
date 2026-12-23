import { useQuery } from "@tanstack/react-query";
import { useCallback } from "react";
import { fleetClient } from "../fleet/clients";
import { useFleetAccount } from "../fleet/useFleetAccount";
import { assetApi, type Asset } from "../../ipc/commands";
import { deviceIdOfHost } from "./hostDetail";
import { t } from "../../i18n";

export const BUILTIN_LOCAL_HOST_ID = "01J0NEXTERMLOCALDEVICE0001";

export interface HostLabelSources {
  assets: readonly Pick<Asset, "id" | "name" | "deletedAt">[] | undefined;
  devices: readonly { id: string; name: string }[] | undefined;
  // True while the asset list or the signed-in account's device list is still loading.
  loading: boolean;
}

// resolveHostLabel names a host id found in a rule or a status row. It returns "" while the answer is not known yet,
// so callers show nothing instead of a wrong "unknown" label. Unresolvable ids keep a short tail to stay distinguishable.
export function resolveHostLabel(id: string | undefined, src: HostLabelSources): string {
  if (!id) return "";
  const asset = src.assets?.find((item) => item.id === id);
  if (asset) {
    const name = asset.name.trim();
    if (asset.deletedAt) return name ? t("{name} (deleted)", { name }) : t("Deleted hosts");
    if (name) return name;
  }
  if (id === BUILTIN_LOCAL_HOST_ID) return t("This computer");
  const deviceId = deviceIdOfHost(id);
  if (deviceId) {
    const name = src.devices?.find((item) => item.id === deviceId)?.name.trim();
    if (name) return name;
  }
  if (src.loading) return "";
  return t("Unnamed host …{slice}", { slice: id.slice(-4) });
}

// Devices are polled and their last_seen_at moves every time. Selecting what a label needs lets React Query hand out the
// same list until an id or a name changes, so the views using labels do not render on every poll.
function deviceNames(result: Awaited<ReturnType<ReturnType<typeof fleetClient>["devices"]>>) {
  return result.devices.map(({ id, name }) => ({ id, name }));
}

// useHostLabeler resolves host ids against assets and, when signed in, managed devices (shared fleet-devices cache).
export function useHostLabeler(): (id: string | undefined) => string {
  const account = useFleetAccount();
  const userId = account.userId;
  const assetsQuery = useQuery({ queryKey: ["assets"], queryFn: () => assetApi.list(), retry: false });
  const devicesQuery = useQuery({
    queryKey: ["fleet-devices", userId],
    queryFn: () => fleetClient().devices(),
    enabled: Boolean(userId),
    select: deviceNames,
    refetchOnWindowFocus: false,
  });
  const loading = assetsQuery.isLoading || account.loading || (Boolean(userId) && devicesQuery.isLoading);
  const assets = assetsQuery.data;
  const devices = devicesQuery.data;
  return useCallback(
    (id: string | undefined) => resolveHostLabel(id, { assets, devices, loading }),
    [assets, devices, loading],
  );
}
