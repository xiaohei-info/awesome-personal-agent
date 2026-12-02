package client

// headerBuild is sent with value "test" by test builds only; a release kernel rejects such requests (§20.4).
const headerBuild = "X-APA-Build"
