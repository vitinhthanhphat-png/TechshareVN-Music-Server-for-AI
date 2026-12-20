package worker

import _ "embed"

//go:embed ytdlp_worker.py
var WorkerScript []byte
