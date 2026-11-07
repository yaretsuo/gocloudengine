package files

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func createFolder(t *testing.T, svc *Service, ownerID uuid.UUID, name string, parentID *uuid.UUID) Folder {
	t.Helper()
	folder, err := svc.CreateFolder(context.Background(), ownerID, name, parentID)
	require.NoError(t, err)
	return folder
}

func TestCreateFolderRootAndChild(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()

	root := createFolder(t, svc, owner, "  Documents ", nil)
	require.Equal(t, "Documents", root.Name)
	require.Nil(t, root.ParentID)

	child := createFolder(t, svc, owner, "Invoices", &root.ID)
	require.NotNil(t, child.ParentID)
	require.Equal(t, root.ID, *child.ParentID)

	roots, err := svc.ListFolders(context.Background(), owner, nil, 0, "")
	require.NoError(t, err)
	require.Len(t, roots.Items, 1)
	require.Equal(t, root.ID, roots.Items[0].ID)

	children, err := svc.ListFolders(context.Background(), owner, &root.ID, 0, "")
	require.NoError(t, err)
	require.Len(t, children.Items, 1)
	require.Equal(t, child.ID, children.Items[0].ID)

	got, err := svc.GetFolder(context.Background(), owner, child.ID)
	require.NoError(t, err)
	require.Equal(t, child.ID, got.ID)
}

func TestCreateFolderDuplicateNameConflict(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()

	root := createFolder(t, svc, owner, "Reports", nil)
	_, err := svc.CreateFolder(context.Background(), owner, "reports", nil)
	requireAppError(t, err, 409, "conflict")

	// The same name is allowed in a different parent.
	createFolder(t, svc, owner, "reports", &root.ID)

	// ...and for a different owner in the root.
	other := createFolder(t, svc, uuid.New(), "Reports", nil)
	require.NotEqual(t, root.ID, other.ID)
}

func TestCreateFolderRejectsForeignParent(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	foreign := repo.addFolder(uuid.New(), "foreign", nil)

	_, err := svc.CreateFolder(context.Background(), testOwner(), "child", &foreign.ID)
	requireAppError(t, err, 404, "not_found")
	require.Len(t, repo.folders, 1, "no child folder may be created")
}

func TestCreateFolderRejectsInvalidName(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)

	for _, name := range []string{"", "..", "a/b"} {
		_, err := svc.CreateFolder(context.Background(), testOwner(), name, nil)
		requireAppError(t, err, 400, "validation_error")
	}
}

func TestListFoldersIsOwnerScopedAndSorted(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()

	repo.addFolder(owner, "zeta", nil)
	repo.addFolder(owner, "Alpha", nil)
	repo.addFolder(uuid.New(), "foreign", nil)

	folders, err := svc.ListFolders(context.Background(), owner, nil, 0, "")
	require.NoError(t, err)
	require.Len(t, folders.Items, 2)
	require.Equal(t, "Alpha", folders.Items[0].Name)
	require.Equal(t, "zeta", folders.Items[1].Name)
}

func TestListFoldersRejectsForeignParent(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	foreign := repo.addFolder(uuid.New(), "foreign", nil).ID

	_, err := svc.ListFolders(context.Background(), testOwner(), &foreign, 0, "")
	requireAppError(t, err, 404, "not_found")
}

func TestListFoldersPaginates1001Children(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()
	for i := range 1001 {
		repo.addFolder(owner, fmt.Sprintf("folder-%04d", i), nil)
	}
	page, err := svc.ListFolders(context.Background(), owner, nil, 0, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1000)
	require.NotEmpty(t, page.NextCursor)
	next, err := svc.ListFolders(context.Background(), owner, nil, 0, page.NextCursor)
	require.NoError(t, err)
	require.Len(t, next.Items, 1)
	require.Empty(t, next.NextCursor)
	require.Equal(t, "folder-1000", next.Items[0].Name)
}

func TestRenameFolder(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()
	folder := createFolder(t, svc, owner, "old", nil)
	createFolder(t, svc, owner, "taken", nil)

	name := "  café "
	updated, err := svc.UpdateFolder(context.Background(), owner, folder.ID, FolderUpdate{Name: &name})
	require.NoError(t, err)
	require.Equal(t, "café", updated.Name)
	require.Equal(t, "café", repo.folders[folder.ID].Name)

	conflict := "TAKEN"
	_, err = svc.UpdateFolder(context.Background(), owner, folder.ID, FolderUpdate{Name: &conflict})
	requireAppError(t, err, 409, "conflict")
}

func TestRenameFolderToItsOwnNameSucceeds(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)
	folder := createFolder(t, svc, testOwner(), "same", nil)

	name := "same"
	updated, err := svc.UpdateFolder(context.Background(), testOwner(), folder.ID, FolderUpdate{Name: &name})
	require.NoError(t, err)
	require.Equal(t, folder.ID, updated.ID)
}

func TestMoveFolderRejectsCycle(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()

	root := createFolder(t, svc, owner, "root", nil)
	child := createFolder(t, svc, owner, "child", &root.ID)
	grandchild := createFolder(t, svc, owner, "grandchild", &child.ID)

	_, err := svc.UpdateFolder(context.Background(), owner, root.ID, FolderUpdate{
		MoveParent: true, ParentID: &grandchild.ID,
	})
	requireAppError(t, err, 409, "conflict")

	_, err = svc.UpdateFolder(context.Background(), owner, child.ID, FolderUpdate{
		MoveParent: true, ParentID: &child.ID,
	})
	requireAppError(t, err, 409, "conflict")

	// The tree is untouched.
	require.Nil(t, repo.folders[root.ID].ParentID)
	require.NotNil(t, repo.folders[child.ID].ParentID)
	require.Equal(t, root.ID, *repo.folders[child.ID].ParentID)
}

func TestMoveFolderToRoot(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()

	root := createFolder(t, svc, owner, "root", nil)
	child := createFolder(t, svc, owner, "child", &root.ID)

	updated, err := svc.UpdateFolder(context.Background(), owner, child.ID, FolderUpdate{
		MoveParent: true, ParentID: nil,
	})
	require.NoError(t, err)
	require.Nil(t, updated.ParentID)
	require.Nil(t, repo.folders[child.ID].ParentID)
}

func TestMoveFolderRejectsForeignParent(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()
	folder := createFolder(t, svc, owner, "mine", nil)
	foreign := repo.addFolder(uuid.New(), "foreign", nil)

	_, err := svc.UpdateFolder(context.Background(), owner, folder.ID, FolderUpdate{
		MoveParent: true, ParentID: &foreign.ID,
	})
	requireAppError(t, err, 404, "not_found")
	require.Nil(t, repo.folders[folder.ID].ParentID)
}

func TestUpdateFolderRequiresAField(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)
	_, err := svc.UpdateFolder(context.Background(), testOwner(), uuid.New(), FolderUpdate{})
	requireAppError(t, err, 400, "validation_error")
}

func TestDeleteFolderRecursivelyHidesSubtreeAndFiles(t *testing.T) {
	svc, repo, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()

	root := createFolder(t, svc, owner, "root", nil)
	child := createFolder(t, svc, owner, "child", &root.ID)

	inside, err := repo.CreateFile(context.Background(), File{
		OwnerID: owner, FolderID: &child.ID, Name: "nested.txt",
	})
	require.NoError(t, err)
	outside, err := repo.CreateFile(context.Background(), File{
		OwnerID: owner, Name: "root-level.txt",
	})
	require.NoError(t, err)

	require.NoError(t, svc.DeleteFolder(context.Background(), owner, root.ID))

	for _, id := range []uuid.UUID{root.ID, child.ID} {
		_, err := svc.GetFolder(context.Background(), owner, id)
		requireAppError(t, err, 404, "not_found")
	}
	require.NotNil(t, repo.folders[child.ID].DeletedAt)
	require.NotNil(t, repo.files[inside.ID].DeletedAt)
	require.Nil(t, repo.files[outside.ID].DeletedAt)

	roots, err := svc.ListFolders(context.Background(), owner, nil, 0, "")
	require.NoError(t, err)
	require.Empty(t, roots.Items)

	_, err = svc.List(context.Background(), owner, &child.ID, 10, "")
	requireAppError(t, err, 404, "not_found")

	// Deleting twice (or a foreign folder) reports 404.
	requireAppError(t, svc.DeleteFolder(context.Background(), owner, root.ID), 404, "not_found")
	requireAppError(t, svc.DeleteFolder(context.Background(), uuid.New(), root.ID), 404, "not_found")
}

func TestFolderIDOR(t *testing.T) {
	svc, _, _ := newTestService(t, 1<<20, 1<<20)
	owner := testOwner()
	attacker := uuid.New()
	folder := createFolder(t, svc, owner, "private", nil)

	_, err := svc.GetFolder(context.Background(), attacker, folder.ID)
	requireAppError(t, err, 404, "not_found")

	name := "stolen"
	_, err = svc.UpdateFolder(context.Background(), attacker, folder.ID, FolderUpdate{Name: &name})
	requireAppError(t, err, 404, "not_found")

	requireAppError(t, svc.DeleteFolder(context.Background(), attacker, folder.ID), 404, "not_found")

	// The owner still sees an untouched folder.
	got, err := svc.GetFolder(context.Background(), owner, folder.ID)
	require.NoError(t, err)
	require.Equal(t, "private", got.Name)
}
