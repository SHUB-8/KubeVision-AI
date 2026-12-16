import React from 'react';
import { AlertTriangle, AlertOctagon } from 'lucide-react';

interface ThresholdValueProps {
  severity: 'normal' | 'warn' | 'crit';
  children: React.ReactNode;
  className?: string;
  title?: string;
  showIcon?: boolean;
}

/**
 * Dual-encoded metric value that supplements warning/critical colors with
 * distinct icon shapes (`AlertTriangle` vs `AlertOctagon`) and `sr-only` labels.
 */
export const ThresholdValue: React.FC<ThresholdValueProps> = ({
  severity,
  children,
  className = '',
  title,
  showIcon = true,
}) => {
  if (severity === 'normal') {
    return (
      <span className={className} title={title}>
        {children}
      </span>
    );
  }

  const isCrit = severity === 'crit';
  return (
    <span
      className={`inline-flex items-center gap-1 ${className}`}
      title={title ?? (isCrit ? 'Critical threshold exceeded' : 'Warning threshold exceeded')}
    >
      {showIcon &&
        (isCrit ? (
          <AlertOctagon className="w-3 h-3 shrink-0" aria-hidden="true" />
        ) : (
          <AlertTriangle className="w-3 h-3 shrink-0" aria-hidden="true" />
        ))}
      <span>{children}</span>
      <span className="sr-only">{isCrit ? ', critical threshold exceeded' : ', warning threshold exceeded'}</span>
    </span>
  );
};
