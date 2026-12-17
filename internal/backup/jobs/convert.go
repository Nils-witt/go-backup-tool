package jobs

import (
	"slices"
	"strings"

	"nilswitt.dev/go-backup-tool/internal/backup/config"
	"nilswitt.dev/go-backup-tool/internal/backup/store"
)

// normalizeServer trims fs's fields, so the stored value is what's used.
func normalizeServer(fs config.FileServer) config.FileServer {
	fs.Name = strings.TrimSpace(fs.Name)
	fs.Type = strings.TrimSpace(fs.Type)
	fs.Endpoint = strings.TrimSpace(fs.Endpoint)
	fs.ServerUUID = strings.TrimSpace(fs.ServerUUID)
	fs.Path = strings.TrimSpace(fs.Path)
	fs.Retention = strings.TrimSpace(fs.Retention)
	fs.TLSCA = strings.TrimSpace(fs.TLSCA)

	return fs
}

// normalizeCommand trims fc's single-line fields and drops empty exclude entries.
func normalizeCommand(fc config.FileCommand) config.FileCommand {
	fc.ID = strings.TrimSpace(fc.ID)
	fc.Cmd = strings.TrimSpace(fc.Cmd)
	fc.Timeout = strings.TrimSpace(fc.Timeout)
	fc.Container = strings.TrimSpace(fc.Container)
	fc.ContainerUser = strings.TrimSpace(fc.ContainerUser)
	fc.Type = strings.TrimSpace(fc.Type)
	fc.Path = strings.TrimSpace(fc.Path)
	fc.Compress = strings.TrimSpace(fc.Compress)
	fc.Exclude = trimAll(fc.Exclude)

	return fc
}

// normalizeJob trims fj's fields and files: entries and drops empty list
// entries.
func normalizeJob(fj config.FileJob) config.FileJob {
	for _, f := range []*string{&fj.Name, &fj.Type, &fj.Key, &fj.GPGBin, &fj.GPGHomedir, &fj.Interval, &fj.StartTime, &fj.StagingDir} {
		*f = strings.TrimSpace(*f)
	}

	fj.NormalizeFiles()

	if src := fj.Source; src != nil {
		fj.Source = &config.FileJobSource{
			Path:     strings.TrimSpace(src.Path),
			Exclude:  trimAll(src.Exclude),
			Watch:    src.Watch,
			Debounce: strings.TrimSpace(src.Debounce),
		}
	}

	fj.Recipients = trimAll(fj.Recipients)
	fj.FailureNotifications = trimAll(fj.FailureNotifications)

	targets := make([]config.FileJobTarget, len(fj.Targets))
	for i, t := range fj.Targets {
		t.Server = strings.TrimSpace(t.Server)
		t.Bucket = strings.TrimSpace(t.Bucket)
		t.Retention = strings.TrimSpace(t.Retention)

		if t.OnError != nil {
			onError := *t.OnError
			onError.Command = strings.TrimSpace(onError.Command)
			t.OnError = &onError
		}

		if t.OnRecover != nil {
			t.OnRecover = &config.FileTargetOnRecover{Command: strings.TrimSpace(t.OnRecover.Command)}
		}

		targets[i] = t
	}

	fj.Targets = targets

	return fj
}

func trimAll(ss []string) []string {
	out := make([]string, 0, len(ss))

	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}

	return out
}

func toStoreServer(fs config.FileServer) store.ServerConfig {
	return store.ServerConfig{
		Name: fs.Name, Type: fs.Type, Endpoint: fs.Endpoint, ServerUUID: fs.ServerUUID, Path: fs.Path, Retention: fs.Retention,
		TLSInsecureSkipVerify: fs.TLSInsecureSkipVerify, TLSSkipHostnameVerify: fs.TLSSkipHostnameVerify, TLSCA: fs.TLSCA,
	}
}

// FileServerFrom converts a stored server back into the definition it was
// entered as, the way FileCommandFrom does for a command.
func FileServerFrom(sc store.ServerConfig) config.FileServer {
	return config.FileServer{
		Name: sc.Name, Type: sc.Type, Endpoint: sc.Endpoint, ServerUUID: sc.ServerUUID, Path: sc.Path, Retention: sc.Retention,
		TLSInsecureSkipVerify: sc.TLSInsecureSkipVerify, TLSSkipHostnameVerify: sc.TLSSkipHostnameVerify, TLSCA: sc.TLSCA,
	}
}

func toStoreCommand(fc config.FileCommand) store.CommandConfig {
	return store.CommandConfig{
		ID: fc.ID, Type: fc.Type, Cmd: fc.Cmd, Timeout: fc.Timeout, Container: fc.Container, ContainerUser: fc.ContainerUser,
		Path: fc.Path, Exclude: fc.Exclude, Compress: fc.Compress,
	}
}

// FileCommandFrom converts a stored command back into the definition it
// was entered as, the way FileJobFrom does for a job.
func FileCommandFrom(cc store.CommandConfig) config.FileCommand {
	return config.FileCommand{
		ID: cc.ID, Type: cc.Type, Cmd: cc.Cmd, Timeout: cc.Timeout, Container: cc.Container, ContainerUser: cc.ContainerUser,
		Path: cc.Path, Exclude: cc.Exclude, Compress: cc.Compress,
	}
}

func toStoreJob(fj config.FileJob) store.JobConfig {
	targets := make([]store.JobTarget, len(fj.Targets))
	for i, t := range fj.Targets {
		targets[i] = toStoreTarget(t)
	}

	return store.JobConfig{
		Name: fj.Name, Type: fj.Type, Source: toStoreSource(fj.Source), Files: toStoreFiles(fj.Files), Key: fj.Key, Targets: targets, Recipients: slices.Clone(fj.Recipients), Armor: fj.Armor,
		GPGBin: fj.GPGBin, GPGHomedir: fj.GPGHomedir, Interval: fj.Interval, StartTime: fj.StartTime, StagingDir: fj.StagingDir,
		FailureNotifications: slices.Clone(fj.FailureNotifications), Disabled: fj.Disabled,
	}
}

func toStoreSource(src *config.FileJobSource) *store.JobSource {
	if src == nil {
		return nil
	}

	return &store.JobSource{Path: src.Path, Exclude: slices.Clone(src.Exclude), Watch: src.Watch, Debounce: src.Debounce}
}

func toStoreFiles(files []config.FileJobFile) []store.JobFile {
	out := make([]store.JobFile, len(files))
	for i, f := range files {
		out[i] = store.JobFile(f)
	}

	return out
}

func toStoreTarget(t config.FileJobTarget) store.JobTarget {
	out := store.JobTarget{Server: t.Server, Bucket: t.Bucket, Retention: t.Retention}

	if e := t.OnError; e != nil {
		out.OnError = &store.JobTargetOnError{Command: e.Command, After: e.After, Repeat: e.Repeat}
	}

	if r := t.OnRecover; r != nil {
		out.OnRecover = &store.JobTargetOnRecover{Command: r.Command}
	}

	return out
}

// FileJobFrom converts a stored job back into the definition it was
// entered as, e.g. to send it to the web UI's edit form.
func FileJobFrom(jc store.JobConfig) config.FileJob {
	fj := config.FileJob{
		Name: jc.Name, Type: jc.Type, Key: jc.Key, Recipients: slices.Clone(jc.Recipients), Armor: jc.Armor,
		Files:  make([]config.FileJobFile, len(jc.Files)),
		GPGBin: jc.GPGBin, GPGHomedir: jc.GPGHomedir, Interval: jc.Interval, StartTime: jc.StartTime, StagingDir: jc.StagingDir,
		FailureNotifications: slices.Clone(jc.FailureNotifications), Disabled: jc.Disabled,
		Targets: make([]config.FileJobTarget, len(jc.Targets)),
	}

	if src := jc.Source; src != nil {
		fj.Source = &config.FileJobSource{Path: src.Path, Exclude: slices.Clone(src.Exclude), Watch: src.Watch, Debounce: src.Debounce}
	}

	for i, f := range jc.Files {
		fj.Files[i] = config.FileJobFile(f)
	}

	for i, t := range jc.Targets {
		fj.Targets[i] = config.FileJobTarget{Server: t.Server, Bucket: t.Bucket, Retention: t.Retention}

		if e := t.OnError; e != nil {
			fj.Targets[i].OnError = &config.FileTargetOnError{Command: e.Command, After: e.After, Repeat: e.Repeat}
		}

		if r := t.OnRecover; r != nil {
			fj.Targets[i].OnRecover = &config.FileTargetOnRecover{Command: r.Command}
		}
	}

	return fj
}
