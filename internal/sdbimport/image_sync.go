package sdbimport

// The all-images pass shared by the import and sync paths.
//
// The old syncImagesFor stored at most one picture and only for performers, skipping any entity that already
// had a picture. That was a safe convergence rule when there was no place to remember which upstream image had
// been stored, but it cannot satisfy "all attached images": a second picture is not a duplicate of the first.
// `import_image_identities` now remembers the source URL, so every URL can be checked BEFORE an HTTP request,
// stored once per source, and linked to every entity that publishes it.

import (
	"context"
	"errors"
	"fmt"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/content"
)

// imageFetcher is the one method the all-images pass needs. An interface rather than a concrete *ImageFetcher
// so the convergence test can count fetches without making real HTTP requests.
type imageFetcher interface {
	Fetch(context.Context, string) ([]byte, error)
}

// syncImagesForEntity stores every image attached to one imported record and links each one to that record.
// An already-known URL is linked again but never fetched again: the same upstream picture appearing on two
// scenes is two local links and one local image.
//
// `er` may be nil; the counters are only for reporting. A failure on one image is counted and the loop goes on,
// because a single dead asset host must not strand a million-record walk.
func (i *Importer) syncImagesForEntity(ctx context.Context, fetcher imageFetcher, entity, sourceID string, localID uuid.UUID, images []SourceImage, er *EntityReport) {
	if fetcher == nil || len(images) == 0 {
		return
	}
	if err := content.RequireFetching(); err != nil {
		countImageFailure(er, fmt.Sprintf("image pass refused: %v", err))
		return
	}
	if localID == uuid.Nil {
		countImageFailure(er, fmt.Sprintf("image pass refused for %s/%s: no local row", entity, sourceID))
		return
	}

	seen := make(map[string]bool, len(images))
	for _, img := range images {
		if img.URL == "" || seen[img.URL] {
			countImageSkipped(er)
			continue
		}
		seen[img.URL] = true
		if er != nil {
			er.ImagesAvailable++
		}

		imageID, known, err := i.findStoredImage(ctx, img.URL)
		if err != nil {
			countImageFailure(er, fmt.Sprintf("looking up image identity for %s: %v", img.URL, err))
			continue
		}

		if !known {
			body, err := fetcher.Fetch(ctx, img.URL)
			if err != nil {
				if errors.Is(err, ErrImageRefused) {
					if er != nil {
						er.ImagesRefused++
					}
					countImageFailure(er, err.Error())
				} else {
					countImageFailure(er, fmt.Sprintf("fetching %s: %v", img.URL, err))
				}
				continue
			}

			url := img.URL
			created, err := i.Factory.Image().Create(ctx, models.ImageCreateInput{
				URL:   &url,
				File:  uploadOf(img.URL, body),
				Types: imageTypesFor(img),
				Date:  img.Date,
			})
			if err != nil {
				countImageFailure(er, fmt.Sprintf("storing %s: %v", img.URL, err))
				continue
			}
			if created == nil || created.ID == uuid.Nil {
				countImageFailure(er, fmt.Sprintf("storing %s returned no image", img.URL))
				continue
			}
			imageID = created.ID
			if err := i.bindImageIdentity(ctx, img.URL, imageID); err != nil {
				countImageFailure(er, fmt.Sprintf("binding image identity for %s: %v", img.URL, err))
				continue
			}
		}

		if err := i.linkImage(ctx, entity, localID, imageID); err != nil {
			countImageFailure(er, fmt.Sprintf("linking image %s to %s %s: %v", imageID, entity, localID, err))
			continue
		}
		if er != nil && !known {
			er.ImagesStored++
		} else if er != nil {
			er.ImagesSkipped++
		}
	}
}

// importImagesFor is the import path's call into the shared image pass. It is deliberately a no-op unless
// -images was requested: metadata-only imports must not spend a request per picture by accident.
func (i *Importer) importImagesFor(ctx context.Context, entity, sourceID string, localID uuid.UUID, images []SourceImage) {
	if i.ImageFetcher == nil {
		return
	}
	i.syncImagesForEntity(ctx, i.ImageFetcher, entity, sourceID, localID, images, nil)
}

func (i *Importer) findStoredImage(ctx context.Context, sourceURL string) (uuid.UUID, bool, error) {
	if i.Identity == nil || i.Source == "" {
		return uuid.Nil, false, nil
	}
	return i.Identity.FindImage(ctx, i.Source, sourceURL)
}

func (i *Importer) bindImageIdentity(ctx context.Context, sourceURL string, imageID uuid.UUID) error {
	if i.Identity == nil || i.Source == "" || i.DryRun {
		return nil
	}
	return i.Identity.BindImage(ctx, i.Source, sourceURL, imageID)
}

// linkImage writes the same row the edit path writes in the end. The service has no image-link operation; going
// through an edit would mean constructing edit data, casting a vote and waiting for it to apply.
func (i *Importer) linkImage(ctx context.Context, entity string, entityID, imageID uuid.UUID) error {
	if i.DryRun {
		return nil
	}
	switch entity {
	case "performer":
		existing, err := i.queries.GetPerformerImages(ctx, entityID)
		if err != nil {
			return err
		}
		for _, row := range existing {
			if row.ID == imageID {
				return nil
			}
		}
		_, err = i.queries.CreatePerformerImages(ctx, []queries.CreatePerformerImagesParams{
			{PerformerID: entityID, ImageID: imageID},
		})
		return err
	case "scene":
		existing, err := i.queries.GetSceneImages(ctx, entityID)
		if err != nil {
			return err
		}
		for _, id := range existing {
			if id == imageID {
				return nil
			}
		}
		_, err = i.queries.CreateSceneImages(ctx, []queries.CreateSceneImagesParams{
			{SceneID: entityID, ImageID: imageID},
		})
		return err
	case "studio":
		existing, err := i.queries.GetStudioImages(ctx, entityID)
		if err != nil {
			return err
		}
		for _, id := range existing {
			if id == imageID {
				return nil
			}
		}
		_, err = i.queries.CreateStudioImages(ctx, []queries.CreateStudioImagesParams{
			{StudioID: entityID, ImageID: imageID},
		})
		return err
	default:
		return fmt.Errorf("entity %q has no image link table in this instance", entity)
	}
}

func countImageFailure(er *EntityReport, message string) {
	if er == nil {
		return
	}
	er.ImagesFailed++
	er.Errors = append(er.Errors, message)
}

func countImageSkipped(er *EntityReport) {
	if er != nil {
		er.ImagesSkipped++
	}
}
