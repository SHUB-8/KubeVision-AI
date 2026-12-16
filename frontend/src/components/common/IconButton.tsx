import React from 'react';

export interface IconButtonProps
  extends Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, 'aria-label'> {
  /** Required accessible name announced to screen readers and voice control. */
  label: string;
  /** Optional expansion state for disclosure / subtree toggle buttons. */
  expanded?: boolean;
  /** When true, fades button in on group hover OR keyboard focus (WCAG 2.4.7). */
  revealOnHoverOrFocus?: boolean;
}

/**
 * Native icon-only `<button type="button">` that guarantees a 24x24px minimum
 * hit target (`min-h-6 min-w-6`) and requires an explicit accessible label.
 */
export const IconButton = React.forwardRef<HTMLButtonElement, IconButtonProps>(
  (
    {
      label,
      title,
      expanded,
      revealOnHoverOrFocus = false,
      className = '',
      children,
      type = 'button',
      ...rest
    },
    ref,
  ) => {
    const revealClass = revealOnHoverOrFocus
      ? 'opacity-0 group-hover:opacity-100 focus:opacity-100 focus-visible:opacity-100'
      : '';

    return (
      <button
        ref={ref}
        type={type}
        aria-label={label}
        aria-expanded={expanded}
        title={title ?? label}
        className={`btn-press min-h-6 min-w-6 inline-flex items-center justify-center rounded-sm transition ${revealClass} ${className}`}
        {...rest}
      >
        {children}
      </button>
    );
  },
);

IconButton.displayName = 'IconButton';
