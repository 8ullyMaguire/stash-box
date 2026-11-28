/** Two-letter monogram for an image-free tile. Never returns an empty string. */
export function initialsOf(label?: string | null): string {
  const words = (label ?? "")
    .trim()
    .split(/[\s\u00a0_-]+/)
    .filter((word) => /[\p{L}\p{N}]/u.test(word));
  if (words.length === 0) return "◆";
  const first = words[0][0];
  const second =
    words.length > 1
      ? words[words.length - 1][0]
      : (words[0][1] ?? first);
  return (first + second).toLocaleUpperCase();
}
