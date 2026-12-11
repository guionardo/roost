# Windows code signing and Device Guard

Status: open issue, discussion deferred
Date: 2026-12-10

## Symptom

On `mauricio`, the `RoostAgent` scheduled task reports `0x41301`
(`SCHED_S_TASK_RUNNING`) but no `roost-agent.exe` process is visible. Running the
wrapper manually shows a Windows **Device Guard policy** block. The wrapper keeps
retrying the blocked executable, which is why the task appears to be running.

`0x800710E0` seen earlier means Task Scheduler refused a request; the wrapper and
task cleanup are handled by the installer. The remaining blocker is Windows
policy refusing the unsigned agent binary.

Current state: `mauricio` is online on `v0.0.20-test`, but unsigned future
binaries may still be blocked. Code signing and the policy exception remain open.

## Root cause

`roost-agent_windows_amd64.exe` has the Ed25519 update-manifest signature, but no
**Authenticode** signature. Device Guard/WDAC, AppLocker, or Smart App Control can
block an unsigned executable even when the agent's own update chain is valid.

These are separate trust layers:

1. **Authenticode** — Windows trusts the PE publisher; checked by Device Guard,
   Smart App Control, AppLocker, and SmartScreen.
2. **Ed25519 manifest signature** — the agent trusts a Roost release; protects
   self-update from a compromised server.

A code-signing certificate is needed for layer 1.

## Goals and constraints

- Sign the Windows agent executable, not only the installer or manifest.
- Sign **before** generating `manifest.json`, so the SHA-256 covers the signed
  file.
- Keep the private key out of the repository and CI logs.
- Use a timestamp service so signatures remain valid after certificate expiry.
- Keep the existing Ed25519 manifest signing; Authenticode is additional.
- Prefer a free option for an open-source project; an internal-only project may
  use an organizational certificate or a policy exception instead.

## Options

| Option | Cost | Trust model | Notes |
|--------|------|-------------|-------|
| SignPath Foundation | Free for eligible OSS | HSM-backed publisher certificate | Best fit if Roost is public OSS; GitHub Action available |
| Certum Open Source Code Signing | Free for eligible OSS | CA-issued certificate | Identity validation and their key/card/cloud process |
| Azure Trusted Signing | Low-cost, not free | Microsoft cloud signing | Identity validation; good for organizations |
| Self-signed certificate | Free | Only machines that trust the cert/policy | Need Trusted Publishers plus WDAC/AppLocker allowance; Smart App Control may still block |
| IT hash/path exception | Policy change | Existing policy trusts the file/path | No signing; needs IT and is per-machine/policy |
| Keep unsigned + disable policy | Free | Weakens endpoint protection | Not recommended; Smart App Control cannot be re-enabled without reset |

Free OSS programs have eligibility and identity requirements; verify current terms
before relying on them.

## Current CI support

The tag workflow already:

- builds server and agent release assets;
- generates and signs the agent manifest;
- optionally Authenticode-signs the Windows agent when
  `WINDOWS_CERT_PFX_BASE64` and `WINDOWS_CERT_PASSWORD` repository secrets are
  present, using `deploy/sign-windows.sh` before manifest generation;
- attests build provenance with GitHub Artifact Attestations.

GitHub attestations are **not** Authenticode signatures and do not satisfy
Device Guard, AppLocker, or Smart App Control. They prove which workflow built
an asset; the Windows policy still needs a trusted publisher certificate or a
hash/path exception.

## Implementation outline

1. Build `dist/roost-agent_windows_amd64.exe`.
2. Sign with one of:
   - Windows SDK `signtool.exe sign /fd SHA256 /td SHA256 /tr <timestamp> ...`;
   - `osslsigncode` from macOS/Linux with a PFX;
   - SignPath's GitHub Action (no local key).
3. Verify with `signtool verify /pa /v`.
4. Run `cmd/agent-manifest` after signing so the manifest SHA-256 matches.
5. Keep the certificate/key in a CI secret or HSM; never commit a PFX.
6. Sign the `.ps1` installer too if execution policy requires it. The `.cmd`
   wrapper cannot be Authenticode-signed.

A `make release` hook can call a configurable signing command between the Windows
build and manifest generation. The GitHub workflow should fail closed if signing
is configured but the key/tool is missing.

## Policy question for `mauricio`

A code-signing certificate alone may not satisfy the existing Device Guard policy.
The policy must trust the publisher certificate, or accept a hash/path rule. Check:

```powershell
Get-WinEvent -LogName "Microsoft-Windows-CodeIntegrity/Operational" -MaxEvents 50 |
  Where-Object { $_.Id -in 3033,3076,3077,3082 } |
  Format-List TimeCreated,Id,Message

Get-WinEvent -LogName "Microsoft-Windows-AppLocker/EXE and DLL" -MaxEvents 20 `
  -ErrorAction SilentlyContinue | Format-List TimeCreated,Id,Message

Get-CimInstance -Namespace root\Microsoft\Windows\DeviceGuard `
  -ClassName Win32_DeviceGuard | Format-List
```

If this is Smart App Control rather than corporate WDAC, signing with a
self-signed certificate is unlikely to help; the policy must be disabled or the
binary must be signed by a trusted publisher.

## Open questions

- Is Roost going to be public open source, or internal-only?
- Which mechanism blocks `mauricio`: WDAC/Device Guard, AppLocker, or Smart App Control?
- Can IT add a publisher or hash exception instead of changing the release process?
- Which free OSS signing provider is acceptable (SignPath vs Certum)?
- Should all Windows release artifacts be signed, or only the agent executable?
- Who owns the certificate/HSM and the rotation/renewal process?
- Is an EV certificate needed for SmartScreen reputation, or is OV sufficient?
