package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

type optionalCatalogID struct {
	id  *string
	set bool
}

func (value *optionalCatalogID) UnmarshalJSON(data []byte) error {
	value.set = true

	return json.Unmarshal(data, &value.id)
}

func decodeTopic(w http.ResponseWriter, r *http.Request) (domain.Topic, bool) {
	var input struct {
		domain.Topic
		CourseID         optionalCatalogID `json:"course_id"`
		ParentTopicID    optionalCatalogID `json:"parent_topic_id"`
		LearningMetadata json.RawMessage   `json:"learning_metadata"`
	}
	if !decode(w, r, &input) {
		return domain.Topic{}, false
	}
	if len(input.LearningMetadata) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(input.LearningMetadata))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input.Topic.LearningMetadata); err != nil {
			writeJSON(w, http.StatusBadRequest,
				apperror.New(apperror.ValidationError, "некорректный learning_metadata", http.StatusBadRequest))

			return domain.Topic{}, false
		}
	}

	input.Topic.CourseID, input.KeepCourseID = input.CourseID.id, !input.CourseID.set
	input.Topic.ParentTopicID, input.KeepParentTopicID = input.ParentTopicID.id, !input.ParentTopicID.set

	return input.Topic, true
}
