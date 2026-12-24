import { useEffect } from "react";
import { installDisabledReasonTap } from "../../app/disabledReason";
import { useAppDialogHandlers } from "../../app/shell/AppBootEffects";
import { ToastStack } from "../../app/shell/ToastStack";
import { RELEASES_PAGE_URL } from "../../app/useUpdate";
import { t } from "../../i18n";
import { DialogHost } from "../../ui/DialogHost";
import { ErrorBoundary } from "../../ui/ErrorBoundary";
import { IconLock } from "../../ui/icons";
import { AccountCard } from "../settings/AccountCard";
import { AuthCard } from "../settings/AuthCard";
import { McpAdminCard } from "../settings/McpAdminCard";
import { ReplayLinksCard } from "./ReplayLinksCard";
import "../settings/settingsLayout.css";

// EncryptedAccountPage is all the browser offers for an end-to-end encrypted account. It shows the account cards of
// the settings page without the app shell. It may only use /auth, /admin and the list of replay links with their
// revocation: the server refuses the rest.
export function EncryptedAccountPage() {
  useAppDialogHandlers();
  useEffect(() => installDisabledReasonTap(), []);
  return (
    <ErrorBoundary title={t("An app interface error occurred")}>
      <main className="nx-pane nx-settings-view nx-account-page h-full overflow-y-auto" aria-label={t("Account")} data-testid="encrypted-account-page">
        <div className="nx-settings-column mx-auto flex w-full max-w-[720px] shrink-0 flex-col gap-3 sm:gap-4">
          <h1 className="text-[15px] font-semibold text-neutral-100">NexTerm</h1>
          <AuthCard sync={<EncryptionCard />} />
          <ReplayLinksCard />
          <AccountCard />
          <McpAdminCard />
        </div>
      </main>
      <ToastStack />
      <DialogHost />
    </ErrorBoundary>
  );
}

function EncryptionCard() {
  return (
    <section className="nx-card" data-testid="encryption-card">
      <div className="mb-1 flex flex-wrap items-center gap-x-2 gap-y-1.5">
        <IconLock size={15} className="text-neutral-400" />
        <h2 className="nx-card-title">{t("End-to-end encryption")}</h2>
        <span className="nx-badge nx-badge-green">{t("On")}</span>
      </div>
      <p className="nx-hint">
        {t("Your data is encrypted and decrypted only on your devices. This server stores it but cannot read it; it still knows your account name, your devices and when they sign in.")}
      </p>
      <p className="nx-hint my-2">
        {t("The browser has no key for your data, so hosts, terminals, files and the AI assistant are used in the NexTerm app. On this page you manage the account.")}
      </p>
      <p className="nx-hint mb-3">
        {t("What you created in the browser before encryption was turned on may still be on the server in readable form. In the app you can copy or save it and then delete it: Settings, \"Data from the browser\".")}
      </p>
      <a className="nx-btn nx-btn-primary nx-btn-sm" href={RELEASES_PAGE_URL} target="_blank" rel="noreferrer">
        {t("Download the NexTerm app")}
      </a>
    </section>
  );
}
