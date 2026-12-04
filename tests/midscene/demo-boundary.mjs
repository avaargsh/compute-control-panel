export const demoOrigin = 'http://127.0.0.1:8081';
const paths = new Set(['/', '/assets/app.js', '/assets/styles.css', '/api/v1/observations']);

// Compare the original URL as well as its parsed components: no alternate
// spellings, query strings, credentials, fragments or normalized traversal.
export function allowDemoRequest(raw, method) {
  if (method !== 'GET' || typeof raw !== 'string') return false;
  try {
    const url = new URL(raw);
    return url.origin === demoOrigin && paths.has(url.pathname) &&
      raw === demoOrigin + url.pathname;
  } catch {
    return false;
  }
}
