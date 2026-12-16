import { useEffect, useRef } from 'react';

const FOCUSABLE_SELECTOR =
  'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function getFocusable(container: HTMLElement): HTMLElement[] {
  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (el) => el.offsetParent !== null || el === document.activeElement,
  );
}

/**
 * Manages modal accessibility: focuses the container on open, marks background
 * siblings inert, traps Tab/Shift+Tab inside the dialog, closes on Escape, and
 * restores focus to the triggering element when unmounted.
 */
export function useDialogFocus(onClose: () => void) {
  const containerRef = useRef<HTMLDivElement>(null);
  const onCloseRef = useRef(onClose);

  useEffect(() => {
    onCloseRef.current = onClose;
  }, [onClose]);

  useEffect(() => {
    const previouslyFocused =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const container = containerRef.current;

    const hiddenSiblings: HTMLElement[] = [];
    let current: HTMLElement | null = container;
    while (current && current.parentElement && current !== document.body) {
      for (const sibling of Array.from(current.parentElement.children)) {
        if (
          sibling instanceof HTMLElement &&
          sibling !== current &&
          sibling.tagName !== 'SCRIPT' &&
          sibling.tagName !== 'STYLE' &&
          !sibling.hasAttribute('data-kv-toast-region') &&
          !sibling.querySelector('[data-kv-toast-region]') &&
          !sibling.inert
        ) {
          sibling.inert = true;
          hiddenSiblings.push(sibling);
        }
      }
      current = current.parentElement;
    }

    if (container) {
      const focusables = getFocusable(container);
      (focusables[0] ?? container).focus();
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        onCloseRef.current();
        return;
      }

      if (event.key !== 'Tab' || !container) return;
      const focusables = getFocusable(container);

      if (focusables.length === 0) {
        event.preventDefault();
        container.focus();
        return;
      }

      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      const active = document.activeElement;
      if (event.shiftKey) {
        if (active === first || active === container || !container.contains(active)) {
          event.preventDefault();
          last.focus();
        }
      } else if (active === last || !container.contains(active)) {
        event.preventDefault();
        first.focus();
      }
    };

    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      for (const el of hiddenSiblings) {
        el.inert = false;
      }
      if (previouslyFocused && document.contains(previouslyFocused)) {
        previouslyFocused.focus();
      }
    };
  }, []);

  return containerRef;
}
