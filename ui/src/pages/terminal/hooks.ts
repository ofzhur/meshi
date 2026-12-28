// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useRef, useState, type RefObject } from 'react';

/** Below that the bar has one line, and the terminal gets the rest. */
const LOW = 420;

/**
 * Keeps an element on the part of the window that can be seen: a phone's keyboard
 * covers the rest, and the browser tells it to nobody else. low says that little
 * is left.
 */
export function useVisibleArea(): { ref: RefObject<HTMLDivElement | null>; low: boolean } {
  const ref = useRef<HTMLDivElement>(null);
  const [low, setLow] = useState(false);
  useEffect(() => {
    const seen = window.visualViewport;
    const place = () => {
      const el = ref.current;
      if (!el) return;
      // Somebody who zooms in sees less of the page, and it stays as large as it was.
      const height = seen ? seen.height * seen.scale : window.innerHeight;
      el.style.height = `${height}px`;
      el.style.top = seen && seen.scale === 1 ? `${seen.offsetTop}px` : '0px';
      setLow(height < LOW);
    };
    place();
    const on: (Window | VisualViewport)[] = seen ? [window, seen] : [window];
    for (const target of on) {
      target.addEventListener('resize', place);
      target.addEventListener('scroll', place);
    }
    return () => {
      for (const target of on) {
        target.removeEventListener('resize', place);
        target.removeEventListener('scroll', place);
      }
    };
  }, []);
  return { ref, low };
}

/** The tab's title while the page is there. */
export function useTitle(title: string): void {
  useEffect(() => {
    const before = document.title;
    return () => {
      document.title = before;
    };
  }, []);
  useEffect(() => {
    document.title = title;
  }, [title]);
}
