package config

type TargetFund struct {
	AMC      string
	Category string
	SearchQ  string
	Keywords []string
}

var TargetFunds = []TargetFund{
	{
		AMC: "ICICI Prudential", Category: "Equity: Mid Cap Direct Growth",
		SearchQ:  "ICICI Prudential Midcap Direct",
		Keywords: []string{"icici", "prudential", "midcap", "direct", "growth"},
	},
	{
		AMC: "HDFC", Category: "Equity: Mid Cap Direct Growth",
		SearchQ:  "HDFC Mid Cap Direct",
		Keywords: []string{"hdfc", "mid", "cap", "direct", "growth"},
	},
	{
		AMC: "Axis", Category: "Equity: Mid Cap Direct Growth",
		SearchQ:  "Axis Midcap Direct",
		Keywords: []string{"axis", "midcap", "direct", "growth"},
	},
	{
		AMC: "SBI", Category: "Equity: Mid Cap Direct Growth",
		SearchQ:  "SBI Magnum Midcap Direct",
		Keywords: []string{"sbi", "magnum", "midcap", "direct", "growth"},
	},
	{
		AMC: "Kotak Mahindra", Category: "Equity: Mid Cap Direct Growth",
		SearchQ:  "Kotak Emerging Equity Direct",
		Keywords: []string{"kotak", "emerging", "equity", "direct", "growth"},
	},
	{
		AMC: "ICICI Prudential", Category: "Equity: Small Cap Direct Growth",
		SearchQ:  "ICICI Prudential Smallcap Direct",
		Keywords: []string{"icici", "prudential", "smallcap", "direct", "growth"},
	},
	{
		AMC: "HDFC", Category: "Equity: Small Cap Direct Growth",
		SearchQ:  "HDFC Small Cap Direct",
		Keywords: []string{"hdfc", "small", "cap", "direct", "growth"},
	},
	{
		AMC: "Axis", Category: "Equity: Small Cap Direct Growth",
		SearchQ:  "Axis Small Cap Direct",
		Keywords: []string{"axis", "small", "cap", "direct", "growth"},
	},
	{
		AMC: "SBI", Category: "Equity: Small Cap Direct Growth",
		SearchQ:  "SBI Small Cap Direct",
		Keywords: []string{"sbi", "small", "cap", "direct", "growth"},
	},
	{
		AMC: "Kotak Mahindra", Category: "Equity: Small Cap Direct Growth",
		SearchQ:  "Kotak Small Cap Direct",
		Keywords: []string{"kotak", "small", "cap", "direct", "growth"},
	},
}

const (
	DBPath        = "./mf_platform.db"
	MFAPIBase     = "https://api.mfapi.in"
	NAVYears      = 10
	ServerPort    = ":8080"
	DailySyncCron = "0 18 * * 1-5"
	MaxPerSecond  = 2
	MaxPerMinute  = 50
	MaxPerHour    = 300
)