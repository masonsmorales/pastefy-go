package integrations

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf16"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/store"
)

// intOption is a numeric command-line option with a short and a long name.
type intOption struct {
	short, long, description string
	value                    int
}

// parseOptions reads "-s 10", "-s10", "-s=10", "--size 10" and "--size=10". It returns false (after printing the
// usage or an error) when the command should stop; help is true for -h/--help.
func parseOptions(name, description string, args []string, opts []*intOption) (ok bool, code int) {
	usage := func() {
		fmt.Printf("Usage: pastefy %s [-hV]", name)
		for _, o := range opts {
			fmt.Printf(" [%s=<%s>]", o.short, strings.TrimPrefix(o.long, "--"))
		}
		fmt.Printf("\n%s\n", description)
		fmt.Printf("  %-30s %s\n", "-h, --help", "Show this help message and exit.")
		for _, o := range opts {
			flag := o.short + ", " + o.long + "=<" + strings.TrimPrefix(o.long, "--") + ">"
			fmt.Printf("  %-30s %s (default: %d)\n", flag, o.description, o.value)
		}
		fmt.Printf("  %-30s %s\n", "-V, --version", "Print version information and exit.")
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-h" || arg == "--help" {
			usage()
			return false, 0
		}
		if arg == "-V" || arg == "--version" {
			fmt.Println("Pastefy CLI")
			return false, 0
		}
		matched := false
		for _, o := range opts {
			var raw string
			switch {
			case arg == o.short || arg == o.long:
				if i+1 >= len(args) {
					fmt.Fprintf(os.Stderr, "Missing required parameter for option '%s'\n", o.long)
					return false, 2
				}
				i++
				raw = args[i]
			case strings.HasPrefix(arg, o.long+"="):
				raw = strings.TrimPrefix(arg, o.long+"=")
			case strings.HasPrefix(arg, o.short+"="):
				raw = strings.TrimPrefix(arg, o.short+"=")
			case strings.HasPrefix(arg, o.short) && len(arg) > len(o.short) && !strings.HasPrefix(arg, "--"):
				raw = strings.TrimPrefix(arg, o.short)
			default:
				continue
			}
			n, err := strconv.Atoi(raw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Invalid value for option '%s': '%s' is not an int\n", o.long, raw)
				return false, 2
			}
			o.value = n
			matched = true
			break
		}
		if !matched {
			fmt.Fprintf(os.Stderr, "Unknown option: '%s'\n", arg)
			usage()
			return false, 2
		}
	}
	return true, 0
}

func addCommands(a *app.App, svc *services) {
	app.AddCommand(app.Command{
		Name:        "automigrateelastic",
		Description: "Automatically migrate elastic to the latest version",
		Run: func(a *app.App, args []string) int {
			if ok, code := parseOptions("automigrateelastic", "Automatically migrate elastic to the latest version", args, nil); !ok {
				return code
			}
			log.Println("Automigrate")
			if svc.elastic == nil {
				log.Println("Elasticsearch isn't configured (set ELASTICSEARCH_URL)")
				return 1
			}
			if err := svc.elastic.Recheck().Migrate(); err != nil {
				log.Printf("Automigration failed: %v", err)
				return 1
			}
			log.Println("Automigrated")
			return 0
		},
	})
	app.AddCommand(app.Command{
		Name:        "syncelastic",
		Description: "Sync data to elasticsearch",
		Run:         func(a *app.App, args []string) int { return syncElastic(a, svc, args) },
	})
	app.AddCommand(app.Command{
		Name:        "syncminio",
		Description: "Sync data to minio",
		Run:         func(a *app.App, args []string) int { return syncMinio(a, svc, args) },
	})
	app.AddCommand(app.Command{
		Name:        "movesmallfilestodb",
		Description: "Automatically moves small S3 files back to DB.",
		Run:         func(a *app.App, args []string) int { return moveSmallFilesToDB(a, svc, args) },
	})
}

// batches runs work for each batch of ids on a fixed number of goroutines, printing the Java server's progress
// lines. The ids are read up front so that pastes leaving the selection while the command runs (because they were
// just synced) don't shift the later batches.
func batches(ids []int, size, iterations, threads int, work func(batch []int)) {
	threads = max(1, threads)
	var synced atomic.Int64
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < threads; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				log.Printf("iteration %d/%d", i+1, iterations)
				from, to := min(i*size, len(ids)), min((i+1)*size, len(ids))
				work(ids[from:to])
				done := synced.Add(int64(size))
				log.Printf("iteration %d/%d done (%d/%d)", i+1, iterations, done, iterations*size)
			}
		}()
	}
	for i := 0; i < iterations; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

func selectIDs(a *app.App, where string, limit, offset int, args ...any) ([]int, error) {
	var ids []int
	args = append(args, limit, offset)
	err := a.DB.Select(&ids, "SELECT `id` FROM `pastefy_pastes` WHERE "+where+" ORDER BY `id` LIMIT ? OFFSET ?", args...)
	return ids, err
}

func syncElastic(a *app.App, svc *services, args []string) int {
	size := &intOption{"-s", "--size", "Batch size", 100}
	iterations := &intOption{"-i", "--iterations", "Iterations", 2000}
	threads := &intOption{"-t", "--threads", "Number of threads", 16}
	if ok, code := parseOptions("syncelastic", "Sync data to elasticsearch", args, []*intOption{size, iterations, threads}); !ok {
		return code
	}
	log.Println("syncing")
	if svc.index == nil {
		log.Println("Elasticsearch isn't configured (set ELASTICSEARCH_URL)")
		return 1
	}
	ids, err := selectIDs(a, "(`indexed_in_elastic` = ? OR `indexed_in_elastic` IS NULL)", size.value*iterations.value, 0, false)
	if err != nil {
		log.Printf("Reading pastes failed: %v", err)
		return 1
	}
	batches(ids, size.value, iterations.value, threads.value, func(batch []int) {
		for _, id := range batch {
			if p := a.Store.PasteByID(id); p != nil {
				svc.index.StorePaste(p)
			}
		}
	})
	log.Println("done")
	return 0
}

func syncMinio(a *app.App, svc *services, args []string) int {
	size := &intOption{"-s", "--size", "Batch size", 100}
	iterations := &intOption{"-i", "--iterations", "Iterations", 500}
	threads := &intOption{"-t", "--threads", "Number of threads", 32}
	if ok, code := parseOptions("syncminio", "Sync data to minio", args, []*intOption{size, iterations, threads}); !ok {
		return code
	}
	log.Println("syncing")
	if svc.objects == nil {
		log.Println("MinIO isn't configured (set MINIO_SERVER, MINIO_ACCESS_KEY and MINIO_SECRET_KEY)")
		return 1
	}
	// Uploaded files keep their bytes in the upload directory, so FILE pastes are left out
	ids, err := selectIDs(a, "(`storage_type` = ? OR `storage_type` IS NULL) AND (`type` IS NULL OR `type` <> ?)",
		size.value*iterations.value, 0, store.StorageDatabase, store.PasteTypeFile)
	if err != nil {
		log.Printf("Reading pastes failed: %v", err)
		return 1
	}
	batches(ids, size.value, iterations.value, threads.value, func(batch []int) {
		for _, id := range batch {
			p := a.Store.PasteByID(id)
			if p == nil || p.GetStorageType() != store.StorageDatabase {
				continue
			}
			ref, err := svc.objects.Store(p, a.Store.Content(p, false))
			if err != nil {
				log.Printf("storing paste %s in S3 failed: %v", p.Key, err)
				continue
			}
			if _, err := a.DB.Exec("UPDATE `pastefy_pastes` SET `content` = ?, `storage_type` = ? WHERE `id` = ?", ref, store.StorageS3, p.ID); err != nil {
				log.Printf("saving the S3 reference of paste %s failed: %v", p.Key, err)
			}
		}
	})
	log.Println("done")
	return 0
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func moveSmallFilesToDB(a *app.App, svc *services, args []string) int {
	size := &intOption{"-s", "--size", "Batch size", 30}
	iterations := &intOption{"-i", "--iterations", "Iterations", 20000}
	threads := &intOption{"-t", "--threads", "Number of threads", 32}
	maxLength := &intOption{"-m", "--maxlength", "Max length of pastefy content", 3000}
	offset := &intOption{"-o", "--offset", "Offset", 0}
	if ok, code := parseOptions("movesmallfilestodb", "Automatically moves small S3 files back to DB.", args,
		[]*intOption{size, iterations, threads, maxLength, offset}); !ok {
		return code
	}
	log.Println("syncing")
	if svc.objects == nil {
		log.Println("MinIO isn't configured (set MINIO_SERVER, MINIO_ACCESS_KEY and MINIO_SECRET_KEY)")
		return 1
	}
	ids, err := selectIDs(a, "`user_id` IS NULL AND `storage_type` = ?", size.value*iterations.value, offset.value, store.StorageS3)
	if err != nil {
		log.Printf("Reading pastes failed: %v", err)
		return 1
	}
	var seen, moved atomic.Int64
	batches(ids, size.value, iterations.value, threads.value, func(batch []int) {
		log.Printf("Size: %d/%d", len(batch), size.value)
		for _, id := range batch {
			p := a.Store.PasteByID(id)
			if p == nil || p.GetStorageType() != store.StorageS3 {
				continue
			}
			content, err := a.Store.ContentErr(p, true)
			if err != nil {
				continue // left in S3: a failed read must not replace the text with nothing
			}
			log.Println(p.Key)
			if utf16Len(content) >= maxLength.value {
				continue
			}
			if err := svc.objects.Delete(p); err != nil {
				log.Printf("removing paste %s from S3 failed: %v", p.Key, err)
				continue
			}
			p.SetContent(content)
			if err := a.Store.UpdatePasteRow(p); err != nil {
				log.Printf("saving paste %s failed: %v", p.Key, err)
				continue
			}
			moved.Add(1)
		}
		seen.Add(int64(size.value))
		log.Printf("New offset: %d", seen.Load()-moved.Load())
	})
	log.Println("done")
	return 0
}
