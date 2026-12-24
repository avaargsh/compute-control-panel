export type ConsoleMode = "demo" | "live";

// The server chooses an explicit HTML entry. Missing or unknown markers
// must not silently select Demo or initiate an observation request.
export function resolveConsoleMode(value: unknown): ConsoleMode | undefined {
  return value === "demo" || value === "live" ? value : undefined;
}
