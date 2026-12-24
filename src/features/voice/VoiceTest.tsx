import { useRef } from "react";
import { IconMic } from "./voiceIcon";
import { t } from "../../i18n";
import { useBuiltinSpeech } from "./builtinSpeech";
import { VoicePanel } from "./VoicePanel";
import { useVoiceInput } from "./useVoiceInput";
import { defaultVoiceDeps, voiceActive, type VoiceDeps } from "./voiceSession";
import { isRemoteProvider, voiceApi, type VoiceApi, type VoiceSettings } from "./voiceApi";

/** How long a test records at most. */
export const VOICE_TEST_SECONDS = 5;

/** The settings a test records with: the form's values, without AI cleanup and capped at a few seconds. */
export function voiceTestSettings(draft: VoiceSettings): VoiceSettings {
  const cap = draft.maxRecordingSeconds > 0 ? Math.min(draft.maxRecordingSeconds, VOICE_TEST_SECONDS) : VOICE_TEST_SECONDS;
  return { ...draft, cleanup: "off", maxRecordingSeconds: cap };
}

/**
 * The settings card's test: it records a few seconds with the form's current, unsaved values through the real
 * pipeline (microphone, silence gate, the configured service) and shows the level, partial text and result or error.
 * A remote service that returned text yields a token that marks exactly these values verified once saved.
 */
export function VoiceTestControl({
  draft,
  disabled,
  onVerified,
  api = voiceApi,
  deps = defaultVoiceDeps,
}: {
  draft: VoiceSettings;
  disabled?: boolean;
  onVerified: (token: string, tested: VoiceSettings) => void;
  api?: VoiceApi;
  deps?: VoiceDeps;
}) {
  const draftRef = useRef(draft);
  draftRef.current = draft;
  const onVerifiedRef = useRef(onVerified);
  onVerifiedRef.current = onVerified;
  const tested = useRef<VoiceSettings | null>(null);
  const [testDeps] = useRefOnce(
    (): VoiceDeps => ({
      ...deps,
      profileNotChosen: undefined, // the test records with the values of the form
      api: {
        ...api,
        settings: async () => {
          tested.current = draftRef.current;
          return voiceTestSettings(draftRef.current);
        },
        start: (options) => api.start({ ...options, test: voiceTestSettings(tested.current ?? draftRef.current) }),
        finalize: (text) => api.finalize(text, voiceTestSettings(tested.current ?? draftRef.current)),
        stop: async (sessionId) => {
          const result = await api.stop(sessionId);
          if (result.verifyToken && tested.current) onVerifiedRef.current(result.verifyToken, tested.current);
          return result;
        },
      },
    }),
  );
  const { controller, state } = useVoiceInput("chat", { deps: testDeps });
  const active = voiceActive(state.phase);
  const builtin = useBuiltinSpeech();

  return (
    <div className="flex flex-col gap-1.5" data-setting="voice-test">
      <span className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          className="nx-btn nx-btn-outline nx-btn-sm"
          disabled={disabled || active}
          onClick={() => void controller.start()}
        >
          <IconMic size={12} />
          {t("Test")}
        </button>
        <span className="nx-hint">
          {isRemoteProvider(draft.provider)
            ? t("Records up to {seconds} seconds with the current (unsaved) settings in the form and recognizes it; the result is not inserted anywhere.", { seconds: VOICE_TEST_SECONDS })
            : builtin.test(VOICE_TEST_SECONDS)}
        </span>
      </span>
      <VoicePanel
        controller={controller}
        state={state}
        mobile={false}
        done={
          <span className="min-w-0 flex-1">
            <span className="block text-green-300">{t("Test succeeded, recognition result:")}</span>
            <span className="nx-voice-partial">{state.raw}</span>
          </span>
        }
      />
    </div>
  );
}

function useRefOnce<T>(create: () => T): [T] {
  const ref = useRef<{ value: T } | null>(null);
  if (ref.current === null) ref.current = { value: create() };
  return [ref.current.value];
}
