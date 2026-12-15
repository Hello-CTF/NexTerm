import { useId, useState } from "react";
import { Select } from "../../ui/Select";
import type { WinRMAuth, WinRMAuthOptions } from "./assetKindFields";
import { t } from "../../i18n";

// The WinRM part of the asset form: the authentication protocol and, for Kerberos, the realm with the KDC and SPN
// overrides folded away, since DNS discovery and HTTP/<host> fit most domains.
export function WinRMAuthFields({
  values,
  onChange,
}: {
  values: WinRMAuthOptions;
  onChange: (patch: Partial<WinRMAuthOptions>) => void;
}) {
  const advancedId = useId();
  const [advancedOpen, setAdvancedOpen] = useState(() => values.kerberosKdc.trim() !== "" || values.kerberosSpn.trim() !== "");
  return (
    <>
      <div className="nx-form-row">
        <label className="nx-label">{t("WinRM authentication protocol")}</label>
        <Select
          ariaLabel={t("WinRM authentication protocol")}
          value={values.auth}
          onChange={(value) => onChange({ auth: value as WinRMAuth })}
          options={[
            { value: "ntlm", label: "NTLM" },
            { value: "kerberos", label: "Kerberos" },
            ...(values.auth === "basic" ? [{ value: "basic", label: t("Basic (plaintext password, HTTPS only)") }] : []),
          ]}
        />
        {values.auth === "kerberos" && (
          <div className="nx-hint mt-1.5">
            {t("↳ Enter the user name as user@domain or DOMAIN\\user, and the host address as the host's fully qualified domain name; messages on the HTTP port are encrypted by Kerberos.")}
          </div>
        )}
      </div>
      {values.auth === "kerberos" && (
        <>
          <div className="nx-form-row">
            <label className="nx-label">{t("Kerberos realm")}</label>
            <input
              className="nx-input"
              aria-label={t("Kerberos realm")}
              value={values.kerberosRealm}
              onChange={(event) => onChange({ kerberosRealm: event.target.value })}
              placeholder={t("Optional, defaults to the domain in the user name, e.g. CORP.EXAMPLE.COM")}
              spellCheck={false}
              autoCapitalize="off"
              autoCorrect="off"
            />
          </div>
          <div className="nx-form-row">
            <button
              type="button"
              className="text-[12px] text-neutral-400 transition-colors hover:text-neutral-100"
              aria-expanded={advancedOpen}
              aria-controls={advancedId}
              onClick={() => setAdvancedOpen((open) => !open)}
            >
              {t("Kerberos advanced settings")}
            </button>
            {advancedOpen && (
              <div id={advancedId} className="mt-2 space-y-2">
                <input
                  className="nx-input"
                  aria-label={t("KDC address")}
                  value={values.kerberosKdc}
                  onChange={(event) => onChange({ kerberosKdc: event.target.value })}
                  placeholder={t("KDC addresses, optional, comma-separated; leave empty to look them up through DNS")}
                  spellCheck={false}
                  autoCapitalize="off"
                  autoCorrect="off"
                />
                <input
                  className="nx-input"
                  aria-label={t("Service principal name (SPN)")}
                  value={values.kerberosSpn}
                  onChange={(event) => onChange({ kerberosSpn: event.target.value })}
                  placeholder={t("SPN, optional, defaults to HTTP/host address")}
                  spellCheck={false}
                  autoCapitalize="off"
                  autoCorrect="off"
                />
                <p className="nx-hint">{t("KDC connections do not go through the proxy and need direct access to TCP port 88.")}</p>
              </div>
            )}
          </div>
        </>
      )}
    </>
  );
}
