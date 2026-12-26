export function providerOriginChanged(previous: string, next: string): boolean {
  try {
    return new URL(previous).origin !== new URL(next).origin
  } catch {
    return previous !== next
  }
}
