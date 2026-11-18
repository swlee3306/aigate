# @@NAME@@

An Expo (React Native, TypeScript) project created by aigate.

    npm ci
    npm run typecheck
    npm test
    npx expo start

The checks run without secrets: `npm ci --ignore-scripts`, `tsc --noEmit` and jest (jest-expo).

## Builds

- Pull requests run `.github/workflows/check.yml` (type check, jest, `expo export`). No secret is used.
- `.github/workflows/eas-build.yml` starts an EAS cloud build. It runs only on pushes to main and by hand, never on pull requests.
- It needs the repository secret `EXPO_TOKEN` (GitHub: Settings, Secrets and variables, Actions). Create the token in your Expo account. aigate never sees it. Without the secret the workflow only prints a notice.
- Before the first EAS build, run `npx eas-cli init` once on your machine to link the project (this writes `extra.eas.projectId` to app.json). The first Android build may also need credentials created interactively with `npx eas-cli build --platform android --profile preview` (not verified here).
- The workflow files, `package.json`, `package-lock.json`, `app.json`, `eas.json` and the tests are protected paths of the gate: changing them needs a person's approval.
