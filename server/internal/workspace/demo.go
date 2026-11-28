package workspace

import (
	"fmt"
	"slices"
	"time"
)

// The shared demo account's sample (typle-r's src/server/demoWorkspace.ts and src/lib/sampleLists.ts): the two sample
// lists with a week of practice, placed in this week and the one before in Japan, two followed official packs, and
// interests already chosen (so the welcome tour is done). The demo is put back to it every day (/api/demo/reset).

// DemoFollowed are the official packs the demo follows: one of programming, one of languages.
var DemoFollowed = []string{"pack-0b27f311-38aa-40aa-9c29-ea17e374e1fe", "pack-english-basic-words"}

// DemoInterests are the interests the demo has chosen.
var DemoInterests = []string{"programming/linux", "language/en"}

// SampleDevice is the device the sample's runs were made on (SAMPLE_DEVICE).
var SampleDevice = Device{ID: "demo-device", Name: "MacBook", Layout: "US"}

// japan is Japan's offset from UTC: the reset runs at 4:00 there, and the dashboard's week starts on Monday at 0:00.
var japan = time.FixedZone("JST", 9*60*60)

// weekStart is Monday 0:00 in Japan of the week of now.
func weekStart(now time.Time) time.Time {
	local := now.In(japan)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, japan)
	return midnight.AddDate(0, 0, -((int(local.Weekday()) + 6) % 7))
}

// sampleRun is a run at, that went wrong once on each of missed (none for a perfect run).
func sampleRun(id string, at time.Time, seconds, accuracy float64, words int, missed ...string) Record {
	mistakes := len(missed)
	record := Record{ID: &id, Time: seconds, Date: FormatTime(at), Mistakes: &mistakes, Accuracy: &accuracy, WordCount: &words, At: at}
	device := SampleDevice
	record.Device = &device
	for _, word := range missed {
		record.Missed = append(record.Missed, MissedWord{Word: word, Count: 1})
	}
	return record
}

func sampleWord(input, annotation string) Word {
	return Word{Display: input, Input: input, Annotation: annotation}
}

// sampleLists are the sample lists at now: eight runs spread evenly between the week's start and now (so the week's
// summary is filled on any day), and three in the week before (so the comparison with last week has something).
func sampleLists(now, start time.Time) []List {
	span := now.Sub(start)
	thisWeek := func(slot int) time.Time { return start.Add(span * time.Duration(slot) / 9) }
	lastWeek := func(daysBefore int) time.Time { return start.AddDate(0, 0, -daysBefore).Add(21 * time.Hour) }
	created := FormatTime(start.AddDate(0, 0, -7))
	return []List{
		{
			ID: "demo-git", Name: "よく使う Git コマンド", Group: "Git", Category: "プログラミング", Tags: []string{"Git"}, CreatedAt: created,
			Words: []Word{
				sampleWord("git status", "作業ツリーの状態を見る"), sampleWord("git add -p", "変更を少しずつステージする"),
				sampleWord("git commit --amend", "直前のコミットを直す"), sampleWord("git switch -c", "新しいブランチを作って移る"),
				sampleWord("git log --oneline", "履歴を1行ずつ見る"), sampleWord("git rebase -i", "コミットを並べ替える・まとめる"),
				sampleWord("git stash", "変更を一時的に退避する"),
			},
			Records: []Record{
				sampleRun("demo-git-1", lastWeek(3), 42.8, 91.4, 7, "git rebase -i", "git commit --amend"),
				sampleRun("demo-git-2", lastWeek(1), 38.1, 94.2, 7, "git rebase -i"),
				sampleRun("demo-git-3", thisWeek(1), 33.5, 97.1, 7, "git add -p"),
				sampleRun("demo-git-4", thisWeek(3), 31.9, 97.6, 7, "git rebase -i"),
				sampleRun("demo-git-5", thisWeek(5), 29.4, 100, 7), sampleRun("demo-git-6", thisWeek(7), 27.6, 100, 7),
			},
		},
		{
			ID: "demo-words", Name: "ITの英単語", Group: "英単語", Category: "語学", Tags: []string{"英語"}, CreatedAt: created,
			Words: []Word{
				sampleWord("deploy", "配置する・公開する"), sampleWord("deprecate", "非推奨にする"), sampleWord("idempotent", "何度実行しても同じ結果になる"),
				sampleWord("latency", "遅延"), sampleWord("throughput", "処理量"), sampleWord("fallback", "代わりの手段"),
			},
			Records: []Record{
				sampleRun("demo-words-1", lastWeek(2), 35.2, 88.9, 6, "idempotent", "throughput"),
				sampleRun("demo-words-2", thisWeek(2), 30.7, 93.8, 6, "idempotent"),
				sampleRun("demo-words-3", thisWeek(4), 28.3, 95.5, 6, "deprecate"),
				sampleRun("demo-words-4", thisWeek(6), 26.1, 97.0, 6, "idempotent"),
				sampleRun("demo-words-5", thisWeek(8), 24.8, 100, 6),
			},
		},
	}
}

// followPack follows followPack (src/lib/followedPacks.ts) with addPackFile's copy: the official pack is added at the
// end as a followed pack (named （2）… when its name is taken) with its lists in the official order, each tied to its
// official list, and the library is then made to follow the catalog.
func followPack(packs []Pack, lists []List, official []OfficialPack, catalogID, packID string, listIDs []string, now time.Time) ([]Pack, []List, error) {
	at := slices.IndexFunc(official, func(entry OfficialPack) bool { return entry.CatalogID == catalogID })
	if at < 0 {
		return nil, nil, fmt.Errorf("no official pack %s", catalogID)
	}
	entry := official[at]
	if len(listIDs) != len(entry.Lists) {
		return nil, nil, fmt.Errorf("%d list ids for the %d lists of %s", len(listIDs), len(entry.Lists), catalogID)
	}
	created := FormatTime(now)
	names := map[string]bool{}
	for _, pack := range packs {
		names[nameKey(pack.Name)] = true
	}
	wanted := trimJS(entry.Pack.Name)
	category, tags := normalizeLabels(entry.Pack.Category, entry.Pack.Tags)
	packs = append(slices.Clone(packs), Pack{
		ID: packID, Name: unique(names, wanted, func(count int) string { return fit(wanted, fmt.Sprintf("（%d）", count), MaxPackName) }),
		Description: trimJS(entry.Pack.Description), Category: category, Tags: tags,
		Origin: &Origin{CatalogID: entry.CatalogID, Version: float64(entry.Version), Followed: true}, CreatedAt: created,
	})
	lists = slices.Clone(lists)
	for n, item := range entry.Lists {
		list := List{ID: listIDs[n], Name: trimJS(item.Name), Levels: slices.Clone(item.Levels), PackID: packID,
			Words: slices.Clone(item.Words), Records: []Record{}, CreatedAt: created, Origin: &ListOrigin{ListID: item.ID}}
		if item.Writing != nil {
			writing := *item.Writing
			list.Writing = &writing
		}
		lists = append(lists, list)
	}
	packs, lists = followOfficial(packs, lists, official)
	return packs, lists, nil
}

// DemoWorkspace is the demo account's workspace at now, following those of catalogIDs that the catalog still has, as
// it is saved: the followed packs' lists without their words.
func DemoWorkspace(now time.Time, catalogIDs []string) (Change, error) {
	official, err := catalog()
	if err != nil {
		return Change{}, err
	}
	packs, lists := convertLibrary(sampleLists(now, weekStart(now)))
	for _, catalogID := range catalogIDs {
		at := slices.IndexFunc(official, func(entry OfficialPack) bool { return entry.CatalogID == catalogID })
		if at < 0 {
			continue
		}
		listIDs := make([]string, len(official[at].Lists))
		for n := range listIDs {
			listIDs[n] = fmt.Sprintf("demo-%s-%d", catalogID, n+1)
		}
		if packs, lists, err = followPack(packs, lists, official, catalogID, "demo-"+catalogID, listIDs, now); err != nil {
			return Change{}, err
		}
	}
	return Change{Packs: packs, Lists: WithoutFollowedWords(packs, lists), Devices: []Device{SampleDevice}, Interests: slices.Clone(DemoInterests)}, nil
}

// Change is a whole workspace to save: its lists (with their records), packs, devices and interests.
type Change struct {
	Lists     []List
	Packs     []Pack
	Devices   []Device
	Interests []string
}
