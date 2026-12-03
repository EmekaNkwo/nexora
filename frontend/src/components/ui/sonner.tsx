"use client";

import { Toaster as SonnerToaster } from "sonner";

import { useResolvedTheme } from "@/hooks/useTheme";

/** App-wide toast outlet; follows the console's resolved light/dark theme. */
export function Toaster() {
  const theme = useResolvedTheme();
  return <SonnerToaster theme={theme} position="bottom-right" richColors closeButton />;
}
