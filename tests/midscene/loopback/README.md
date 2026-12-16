# CCP × Midscene screenshot adapter pilot

Midscene Core 1.19.0, locked by npm. The SDK's actual aiAssert sends one screenshot-only image payload per case to a loopback OpenAI-compatible test endpoint. The local endpoint uses Tesseract on the received pixels, returns Midscene's structured Boolean response, and the harness verifies the parsed result, call count and OCR provenance. No external vision model or credential is used, even though the test protocol uses the model-name string gpt-4o. The images come from the previously verified Chromium synthetic GPU journey, or separately rendered negative controls.

## Reproduce
Requires Node 24, npm, and Tesseract with the English data.
    npm ci --ignore-scripts (from tests/midscene)
    sh loopback/run-local.sh (from tests/midscene)

Two real Chromium captures produce true; controls for incorrect number on both layouts, missing value, and ambiguous values produce false. The output records source and transported SHA-256 separately because the SDK re-encodes images. CI uploads only JSON receipts; HTML generation is disabled in this lane.

The result validates the screenshot adapter and assertion contract, not the accuracy or behavior of an external vision model, live device operation, hardware availability, or production CI.
