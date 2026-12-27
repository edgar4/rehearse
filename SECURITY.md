# Security

## Reporting a vulnerability

Please do not open a public issue. Use **Report a vulnerability** on the Security tab of the GitHub repository, which only the maintainers can read. Describe the version, the platform, what an attacker needs, and what they gain. Use synthetic data; never send real backups or credentials.

Only the newest version gets fixes while the project is in early development.

## What Thawtest protects against

| Threat | Protection |
|---|---|
| A plan reads files it should not | Backups must lie below a folder that the operator approves. Links are refused. |
| You approve something by mistake | A question names the exact folder, server or image, and only a typed yes counts. Scripts have to state their approvals as flags. |
| A plan contacts an unexpected server | The S3 source uses only endpoints that the operator approves, follows no redirects and ignores proxy settings. |
| A backup is hostile | Paths that leave the workspace, links, devices and repeated names are refused. Size and file count are limited while unpacking. |
| A restored application reaches production | Its network has no route out, which is tested before the application starts. If the test is not possible, the run is refused. |
| Another machine starts a plan here | Only plans that were registered here can run, with the approvals given here. |
| Cleanup deletes the wrong thing | Only resources that carry the secret token of the run are removed. Anything doubtful is kept and reported. |
| Secrets end up in reports | Reports contain fixed messages, no restored content, no host paths and no credentials. |
| Another web site controls the dashboard | It listens only on this machine, needs a token, checks host and origin, and needs a second secret for every change. |

## What it does not protect against

- **Weak container boundaries.** Containers share the kernel. A hostile application could break out. Use trusted applications on a dedicated machine.
- **Other web servers on the same machine.** Browsers send the dashboard cookie to every port of this machine. Do not open a local web page that you do not trust while you are signed in, and sign out when you are done.
- **Hostile plugins.** A plugin is a program that runs as your user. Thawtest pins its exact content and removes your environment variables, but does not confine it.
- **Other programs of the same user.** They can read the state folder, including the dashboard token.
- **Machines that lie.** In a rehearsal on several machines, each one reports on its own run.
- **An untrustworthy backup system.** Thawtest takes the age of a backup from its metadata and cannot check it independently.
- **Data left after a crash.** If Thawtest is killed, restored data stays until you run `thawtest cleanup`.

The state folder can contain restored data during a run, and always contains plans and reports. It must be readable only by you. Plans are stored as they are, so do not put secrets into them, for example into `env`.

The [security review](https://thawtest.edgar.co.ke/security-review.html) lists the tests behind each protection, the findings and what is not covered.
