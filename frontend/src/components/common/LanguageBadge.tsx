import React from 'react';
import { languageLabel } from '../../lib/format';

export const LanguageBadge: React.FC<{ language: string }> = ({ language }) => {
  const label = languageLabel(language);
  if (!label) return null;
  return (
    <span
      title={`Runtime language reported by the service's traces: ${language}`}
      className="inline-flex items-center px-1.5 py-px rounded bg-slate-800 border border-slate-700 text-[10px] leading-4 text-slate-300 whitespace-nowrap"
    >
      {label}
    </span>
  );
};
