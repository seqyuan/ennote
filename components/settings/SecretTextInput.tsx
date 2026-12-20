"use client";

import { Eye, EyeOff } from "lucide-react";
import { useState } from "react";
import { useT } from "@/components/LocaleProvider";

/** Secret input matching dsh's 32px field, with a reveal toggle. */
export function SecretTextInput({ value, onChange, placeholder, ariaLabel }: {
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  ariaLabel?: string;
}) {
  const [visible, setVisible] = useState(false);
  const t = useT();
  return (
    <span className="settings-models-secret">
      <input
        type={visible ? "text" : "password"}
        value={value}
        placeholder={placeholder}
        aria-label={ariaLabel}
        autoComplete="off"
        spellCheck={false}
        onChange={(event) => onChange(event.target.value)}
      />
      <button
        type="button"
        className="settings-models-secret-toggle"
        title={visible ? t("settings.models.hideKey") : t("settings.models.showKey")}
        aria-label={visible ? t("settings.models.hideKey") : t("settings.models.showKey")}
        onClick={() => setVisible((current) => !current)}
      >
        {visible ? <EyeOff size={13} aria-hidden="true" /> : <Eye size={13} aria-hidden="true" />}
      </button>
    </span>
  );
}
