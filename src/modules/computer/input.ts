/**
 * OS-independent contract for desktop input. Each OS folder implements it:
 * Linux uses ydotool (with fallbacks), Windows would use SendInput and macOS
 * CGEvent. Plain data in, plain data out, so it maps to a Go interface.
 */
export type MouseButton = "left" | "right" | "middle";
export type ScrollDirection = "up" | "down" | "left" | "right";

export interface InputBackend {
  keyboardType(text: string): Promise<{ typed: boolean; backend: string; characters: number }>;
  keyboardShortcut(shortcut: string): Promise<{ pressed: boolean; backend: string; shortcut: string }>;
  mouseMove(x: number, y: number, relative?: boolean): Promise<{ moved: boolean; backend: string; x: number; y: number; relative: boolean }>;
  mouseClick(button?: MouseButton, clicks?: number): Promise<{ clicked: boolean; backend: string; button: MouseButton; clicks: number }>;
  mouseScroll(direction: ScrollDirection, amount?: number): Promise<{ scrolled: boolean; backend: string; direction: ScrollDirection; amount: number }>;
}
