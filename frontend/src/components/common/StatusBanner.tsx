import React from 'react';

interface StatusBannerProps {
  variant?: 'info' | 'warning' | 'error';
  className?: string;
  children: React.ReactNode;
}

/**
 * Shared accessible status/error banner exposing `role="status"` (`polite`) or
 * `role="alert"` (`assertive`) consistently across views.
 */
export const StatusBanner: React.FC<StatusBannerProps> = ({
  variant = 'info',
  className = '',
  children,
}) => {
  const isAlert = variant === 'error';
  return (
    <div
      role={isAlert ? 'alert' : 'status'}
      aria-live={isAlert ? 'assertive' : 'polite'}
      className={className}
    >
      {children}
    </div>
  );
};
