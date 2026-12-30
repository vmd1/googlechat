package gchatfmt

import (
	pb "google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

// MakeAnnotation returns a formatting annotation.
func MakeAnnotation(start, length int32, format proto.FormatMetadata_FormatType) *proto.Annotation {
	return MakeAnnotationFromMetadata(proto.AnnotationType_FORMAT_DATA, start, length, &proto.Annotation_FormatMetadata{
		FormatMetadata: &proto.FormatMetadata{FormatType: format.Enum()},
	})
}

// MakeAnnotationFromMetadata returns an annotation which is rendered inline.
func MakeAnnotationFromMetadata(typ proto.AnnotationType, start, length int32, metadata proto.MetadataAssociatedValue) *proto.Annotation {
	return &proto.Annotation{
		Type:           typ.Enum(),
		StartIndex:     pb.Int32(start),
		Length:         pb.Int32(length),
		ChipRenderType: proto.Annotation_DO_NOT_RENDER.Enum(),
		Metadata:       metadata,
	}
}
