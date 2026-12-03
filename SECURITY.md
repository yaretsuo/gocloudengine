# Security policy

Security fixes for the 1.0 series are prepared on the current release line. The release candidate is for acceptance testing. Older beta revisions are outside this maintenance line.

Report vulnerabilities privately through **Security → Report a vulnerability** if the repository offers that option. If it is unavailable, contact a maintainer for a private channel and share only the request for contact in public. Include the affected version, Git SHA or image digest, deployment profile, expected behavior, observed impact and a minimal reproduction with synthetic data. Keep credentials, tokens, private URLs, user files and database dumps out of the report. [Repository security page](https://github.com/yaretsuo/gocloudengine/security)

Release validation runs independent gates for the runtime image and test dependencies. Both gate results are recorded against the tested revision. The workflows retain SBOMs and raw findings for review. [Dependency audit](https://github.com/yaretsuo/gocloudengine/actions/workflows/security.yml)
