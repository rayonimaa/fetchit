package test

import "fetchit/modules"

type (
	FileMeta            = modules.FileMeta
	RenameOptions       = modules.RenameOptions
	Config              = modules.Config
	TidalURLInfo        = modules.TidalURLInfo
	QobuzURLInfo        = modules.QobuzURLInfo
	SpotifyTrack        = modules.SpotifyTrack
	YTSearchCandidate   = modules.YTSearchCandidate
	VerifyStatus        = modules.VerifyStatus
	VerifyResult        = modules.VerifyResult
	FingerprintVerifier = modules.FingerprintVerifier
	AcoustIDVerifier    = modules.AcoustIDVerifier
	AudDVerifier        = modules.AudDVerifier
	VerifyItem          = modules.VerifyItem
	VerifyBatchDeps     = modules.VerifyBatchDeps
	RateLimiter         = modules.RateLimiter
	TrackMeta           = modules.TrackMeta
	MetadataOptions     = modules.MetadataOptions
	ContainerTagMode    = modules.ContainerTagMode
	YTDlpFormat         = modules.YTDlpFormat
	YTDlpInfo           = modules.YTDlpInfo
	LucidaInfoWrapper   = modules.LucidaInfoWrapper
	LucidaTrack         = modules.LucidaTrack
	LucidaAlbumMeta     = modules.LucidaAlbumMeta
	LucidaArtist        = modules.LucidaArtist
	LucidaCoverArtwork  = modules.LucidaCoverArtwork
	TidalTrackItem      = modules.TidalTrackItem
	TidalAlbumResponse  = modules.TidalAlbumResponse
	TidalAlbumMeta      = modules.TidalAlbumMeta
	TidalArtist         = modules.TidalArtist
	QobuzTrackItem      = modules.QobuzTrackItem
	QobuzAlbumResponse  = modules.QobuzAlbumResponse
)

const (
	VerifyStatusMatched    = modules.VerifyStatusMatched
	VerifyStatusMismatch   = modules.VerifyStatusMismatch
	VerifyStatusUnverified = modules.VerifyStatusUnverified
	TagModeAttachedPic     = modules.TagModeAttachedPic
	TagModeVorbisPicture   = modules.TagModeVorbisPicture
	TagModeTagsOnlyAudio   = modules.TagModeTagsOnlyAudio
	TagModeVideoTagsOnly   = modules.TagModeVideoTagsOnly
)

var (
	generateFilename              = modules.GenerateFilename
	defaultRenameOptions          = modules.DefaultRenameOptions
	sanitizeBaseName              = modules.SanitizeBaseName
	resolvePath                   = modules.ResolvePath
	moveFile                      = modules.MoveFile
	ErrNoNamerInput               = modules.ErrNoNamerInput
	ErrNoNamingFields             = modules.ErrNoNamingFields
	isQobuzURL                    = modules.IsQobuzURL
	parseQobuzURL                 = modules.ParseQobuzURL
	computeQobuzRequestSig        = modules.ComputeQobuzRequestSig
	getActiveQobuzSession         = modules.GetActiveQobuzSession
	buildYtdlpOutputTemplate      = modules.BuildYtdlpOutputTemplate
	cleanupIntermediateFiles      = modules.CleanupIntermediateFiles
	isTidalURL                    = modules.IsTidalURL
	parseTidalURL                 = modules.ParseTidalURL
	parseDashManifest             = modules.ParseDashManifest
	mapTidalQuality               = modules.MapTidalQuality
	getTidalCoverURL              = modules.GetTidalCoverURL
	ParseLinkInput                = modules.ParseLinkInput
	ParseLinks                    = modules.ParseLinks
	normalizeTrackText            = modules.NormalizeTrackText
	textSimilarity                = modules.TextSimilarity
	hasVersionConflict            = modules.HasVersionConflict
	compareTrackMetadata          = modules.CompareTrackMetadata
	scoreYouTubeCandidate         = modules.ScoreYouTubeCandidate
	selectBestYouTubeCandidate    = modules.SelectBestYouTubeCandidate
	newConfiguredVerifier         = modules.NewConfiguredVerifier
	verifyAndCorrectBatch         = modules.VerifyAndCorrectBatch
	verifyAndCorrectBatchWithDeps = modules.VerifyAndCorrectBatchWithDeps
	newRateLimiter                = modules.NewRateLimiter
	isVideoContainer              = modules.IsVideoContainer
	classifyContainer             = modules.ClassifyContainer
	metaTempPath                  = modules.MetaTempPath
	formatTrackTag                = modules.FormatTrackTag
	normalizeDateTag              = modules.NormalizeDateTag
	planMetadataFFmpegArgs        = modules.PlanMetadataFFmpegArgs
	inspectCoverArt               = modules.InspectCoverArt
	coverScaleFilter              = modules.CoverScaleFilter
	prepareCoverArt               = modules.PrepareCoverArt
	buildVorbisPictureBlockBase64 = modules.BuildVorbisPictureBlockBase64
	newCoverCache                 = modules.NewCoverCache
	embedBasicMetadata            = modules.EmbedBasicMetadata
	embedBasicMetadataWithOptions = modules.EmbedBasicMetadataWithOptions
	parseYTDlpInfoJSON            = modules.ParseYTDlpInfoJSON
	extractYouTubeTrackMeta       = modules.ExtractYouTubeTrackMeta
	extractSpotifyTrackMeta       = modules.ExtractSpotifyTrackMeta
	parseLucidaEnclosedJSON       = modules.ParseLucidaEnclosedJSON
	extractLucidaTrackMeta        = modules.ExtractLucidaTrackMeta
	extractOfficialTidalTrackMeta = modules.ExtractOfficialTidalTrackMeta
	upgradeTidalLucidaCoverURL    = modules.UpgradeTidalLucidaCoverURL
	extractOfficialQobuzTrackMeta = modules.ExtractOfficialQobuzTrackMeta
	upgradeQobuzCoverURL          = modules.UpgradeQobuzCoverURL
	resolveToolBinary             = modules.ResolveToolBinary
	getBinDir                     = modules.GetBinDir
	ffmpegBinaryName              = modules.FFmpegBinaryName
	ffprobeBinaryName             = modules.FFprobeBinaryName
)
