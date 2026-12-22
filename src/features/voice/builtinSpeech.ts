import { useEffect, useState } from "react";
import { DESKTOP } from "../../ipc/env";
import { isMac } from "../../app/platform";
import { t } from "../../i18n";
import { androidSpeechHost, missingSpeechServiceText, speechServiceName, type AndroidSpeechStatus } from "./androidSpeech";
import { browserSpeechAvailable } from "./browserSpeech";

export interface BuiltinSpeech {
  label: string;
  /** Who recognizes the speech, or why it is unavailable. */
  description: string;
  /** Where the audio goes. */
  privacy: string;
  test: (seconds: number) => string;
}

const systemLabel = () => t("System speech recognition (no key needed)");
const systemTest = (seconds: number) =>
  t("Records up to {seconds} seconds with the system's speech recognition; the result is not inserted anywhere.", { seconds });

function androidSpeech(status: AndroidSpeechStatus | null | undefined): BuiltinSpeech {
  const service = speechServiceName(status?.service ?? "");
  const missing = !!status && !status.available && !status.onDevice;
  const text = !status ? "" : missing
    ? missingSpeechServiceText()
    : !status.onDevice
      ? t("The audio goes to {service}, which may send it to its servers. NexTerm does not save it.", { service })
      : status.available
        ? t("Recognized on this device when the language is installed. Otherwise the audio goes to {service}, which may send it to its servers. NexTerm does not save it.", { service })
        : t("Recognized on this device; the audio is not sent anywhere.");
  return {
    label: systemLabel(),
    description: missing ? t("Unavailable in this environment") : status?.onDevice ? t("Recognized on this device when possible") : status ? t("Processed by {service}", { service }) : "",
    privacy: text,
    test: systemTest,
  };
}

/** How the settings describe the engine without a key: it is a different one in a browser, an Apple app and Android. */
export function useBuiltinSpeech(): BuiltinSpeech {
  const [status, setStatus] = useState<AndroidSpeechStatus | null | undefined>(undefined);
  useEffect(() => {
    let alive = true;
    void androidSpeechHost()?.speechStatus().then((next) => {
      if (alive) setStatus(next);
    }, () => undefined);
    return () => {
      alive = false;
    };
  }, []);
  if (androidSpeechHost()) return androidSpeech(status);
  // The WebView of the macOS, iPhone and iPad apps hands the audio to Apple's speech recognition.
  if (DESKTOP && isMac() && browserSpeechAvailable()) {
    return {
      label: systemLabel(),
      description: t("Processed by {service}", { service: "Apple" }),
      privacy: t("The audio goes to Apple's speech recognition, which may process it on Apple's servers. NexTerm does not save it."),
      test: systemTest,
    };
  }
  return {
    label: t("Built-in browser recognition (no key needed)"),
    description: browserSpeechAvailable() ? t("Processed by the browser vendor") : t("Unavailable in this environment"),
    privacy: t("Built-in browser recognition processes audio on the browser vendor's side (for example, Chrome sends it to Google). The apps for Windows and Linux usually do not provide it."),
    test: (seconds) => t("Records up to {seconds} seconds with the browser's built-in recognition; the result is not inserted anywhere.", { seconds }),
  };
}
