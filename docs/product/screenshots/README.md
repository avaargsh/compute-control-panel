# Actual CCP React Demo screenshots

These unmodified PNGs come from the real Chromium browser acceptance of
CCP's synthetic Demo. They show resource reports, not physical GPU inventory,
free capacity, utilization or production device health.

- [Successful React Console CI run](https://github.com/avaargsh/compute-control-panel/actions/runs/51483010239)
- Tested source commit: `37e22fa5135ec500af2f59b9401992315379283e`
- Tested source tree: `3d7ad73123722a9e3a100a16b604aedd5269592b`
- The actual UI merge [5b79e7a](https://github.com/avaargsh/compute-control-panel/commit/5b79e7a65ccee90e0b8b3883225bb018d6c1c421)
  has exactly that tree. Subsequent documentation-only edits do not change
  the application shown here.
- Original [browser evidence artifact](https://github.com/avaargsh/compute-control-panel/actions/runs/51483010239/artifacts/17726805212)
  SHA-256: `66b78a16a22161f35720f2f39859b55a367a8ea80baa3a59c6b586c001584925`.
  CI artifacts may expire and GitHub may require sign-in.

## Desktop

![Synthetic GPU resource reports, light theme, 1440 px](demo-light-gpus-1440.png)

![Synthetic GPU resource reports, dark theme, 1440 px](demo-dark-gpus-1440.png)

## Mobile

The full page is vertically scrollable. The report table has its own
horizontal scrolling region on narrow screens.

![Synthetic Demo, light theme, 390 px](demo-light-gpus-390.png)

![Synthetic Demo, dark theme, 390 px](demo-dark-gpus-390.png)

## Install the matching unsigned candidate

Download the verified [Linux amd64 React preview artifact](https://github.com/avaargsh/compute-control-panel/actions/runs/51483010239/artifacts/17725813077)
while retained. It is a CI candidate, not a GitHub Release. Verify the
outer ZIP against the digest recorded with the CI artifact
(`c3fac2f0e74225272525b19783d442fcba92869065d6ea2ab43373f8f69bc247`).
The contained archive `ccp-react-preview-37e22fa5135ec500af2f59b9401992315379283e-linux-amd64.tar.gz`
has SHA-256 `9ac26be17367365152b222c5a4ee143c5ed6a2043f8b48d7db76af929ed24e05`.
Use the trusted [React preview verifier and installation guide](../../operations/REACT-PREVIEW-BUNDLE.md)
from the verified source revision above. No signature or production acceptance
is asserted. If the download has expired, build the pinned source revision in
a new checkout using the [README](../../../README.md).
