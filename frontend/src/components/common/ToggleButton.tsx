import React from 'react';

export interface ToggleButtonProps
  extends Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, 'aria-pressed'> {
  /** Required boolean pressed state exposed via `aria-pressed`. */
  pressed: boolean;
}

/**
 * Accessible toggle `<button type="button">` enforcing `aria-pressed` and at
 * least 24px vertical target sizing.
 */
export const ToggleButton: React.FC<ToggleButtonProps> = ({
  pressed,
  className = '',
  children,
  type = 'button',
  ...rest
}) => (
  <button
    type={type}
    aria-pressed={pressed}
    className={`min-h-6 inline-flex items-center justify-center ${className}`}
    {...rest}
  >
    {children}
  </button>
);

export interface ToggleGroupProps {
  label: string;
  className?: string;
  children: React.ReactNode;
}

/** Named group container for related toggle controls (`role="group"`). */
export const ToggleGroup: React.FC<ToggleGroupProps> = ({ label, className = '', children }) => (
  <div role="group" aria-label={label} className={className}>
    {children}
  </div>
);
