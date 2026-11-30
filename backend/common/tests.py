import io
from datetime import timedelta
from io import BytesIO, StringIO
from unittest.mock import ANY, patch, MagicMock
from PIL import Image
from django.core.files.uploadedfile import SimpleUploadedFile
from django.core.management import call_command
from django.db import IntegrityError, transaction
from django.db.models.query import QuerySet
from django.test import override_settings
from django.utils import timezone
from rest_framework.test import APITestCase
from users.models import User
from couples.models import Membership
from couple_invitations.models import Invitation
from cabinets.models import Cabinet
from jars.models import Jar
from memories.models import Comment, Memory, Reaction
from photos.models import Photo

class WorkflowTests(APITestCase):
    def setUp(self):
        self.alice = User.objects.create_user(username='alice', password='Str0ng-pass!', display_name='Alice')
        self.bob = User.objects.create_user(username='bob', password='Str0ng-pass!', display_name='Bob')
        self.other = User.objects.create_user(username='other', password='Str0ng-pass!', display_name='Other')
    def auth(self, user):
        self.client.force_authenticate(user)
    def invite(self, sender, recipient):
        self.auth(sender)
        response = self.client.post('/api/couple-invitations/', {'tag': recipient.tag})
        self.assertEqual(response.status_code, 201)
        return response.data['id']
    def accept(self, user, invitation_id):
        self.auth(user)
        return self.client.post(f'/api/couple-invitations/{invitation_id}/accept/')
    def pair(self):
        invitation_id = self.invite(self.alice, self.bob)
        self.assertEqual(self.accept(self.bob, invitation_id).status_code, 200)
        return invitation_id
    def setup_memory(self):
        self.pair()
        cabinet = Cabinet.objects.get()
        response = self.client.post('/api/jars/', {'cabinet': cabinet.pk, 'name': 'Hẹn hò'})
        self.assertEqual(response.status_code, 201)
        response = self.client.post('/api/memories/', {'jar': response.data['id'], 'title': 'Cà phê', 'date': '2026-11-15'})
        self.assertEqual(response.status_code, 201)
        return Memory.objects.get()
    @patch('photos.services.storage')
    def test_partner_can_delete_memory_the_other_created(self, storage):
        memory = self.setup_memory()
        partner = self.bob if memory.author == self.alice else self.alice
        self.auth(partner)
        self.assertEqual(self.client.delete(f'/api/memories/{memory.pk}/').status_code, 204)
        self.assertFalse(Memory.objects.exists())
    def test_partner_can_add_memory_to_jar_the_other_created(self):
        memory = self.setup_memory()  # jar and first memory created by Bob
        self.auth(self.alice)
        response = self.client.post('/api/memories/', {'jar': memory.jar_id, 'title': 'Trà sữa', 'date': '2026-11-16'})
        self.assertEqual(response.status_code, 201)
        self.assertEqual(response.data['author'], self.alice.pk)
    def test_one_cabinet_per_couple_and_year(self):
        self.pair()
        existing = Cabinet.objects.get()
        self.auth(self.alice)  # Alice's app did not know the cabinet exists yet
        response = self.client.post('/api/cabinets/', {'name': 'Tủ thương', 'year': existing.year})
        self.assertEqual(response.status_code, 201)
        self.assertEqual(response.data['id'], existing.pk)
        self.assertEqual(Cabinet.objects.count(), 1)
        other_year = self.client.post('/api/cabinets/', {'name': 'Tủ thương', 'year': existing.year + 1}).data['id']
        response = self.client.patch(f'/api/cabinets/{other_year}/', {'year': existing.year})
        self.assertEqual(response.status_code, 400)
        with self.assertRaises(IntegrityError), transaction.atomic():
            Cabinet.objects.create(couple=existing.couple, name='Trùng', year=existing.year)
    def test_registration_login_logout(self):
        response = self.client.post('/api/auth/register/', {'username': 'new', 'password': 'secure-l0ng-password', 'display_name': 'Minh'})
        self.assertEqual(response.status_code, 201)
        self.client.credentials(HTTP_AUTHORIZATION='Token ' + response.data['token'])
        self.assertEqual(self.client.get('/api/users/me/').status_code, 200)
        self.assertEqual(self.client.post('/api/auth/logout/').status_code, 204)
        self.assertEqual(self.client.get('/api/users/me/').status_code, 401)
    def test_user_tag_generated_and_exposed(self):
        self.assertRegex(self.alice.tag, r'^#[A-Z0-9]{8}$')
        self.assertRegex(self.alice.tag[1:], r'[A-Z]')
        self.assertRegex(self.alice.tag[1:], r'[0-9]')
        self.assertEqual(len({self.alice.tag, self.bob.tag, self.other.tag}), 3)
        self.auth(self.alice)
        self.assertEqual(self.client.get('/api/users/me/').data['tag'], self.alice.tag)
        self.client.patch('/api/users/me/', {'tag': '#AAAA1111'})
        self.alice.refresh_from_db()
        self.assertNotEqual(self.alice.tag, '#AAAA1111')
    def test_invite_by_tag_validation(self):
        self.auth(self.alice)
        self.assertEqual(self.client.post('/api/couple-invitations/', {'tag': self.alice.tag}).status_code, 400)
        self.assertEqual(self.client.post('/api/couple-invitations/', {'tag': '#NOPE0000'}).status_code, 400)
        # Tag is accepted without '#' and in lowercase.
        response = self.client.post('/api/couple-invitations/', {'tag': self.bob.tag[1:].lower()})
        self.assertEqual(response.status_code, 201)
        self.assertEqual(response.data['recipient']['tag'], self.bob.tag)
        # Re-inviting the same person returns the pending invitation.
        self.assertEqual(self.client.post('/api/couple-invitations/', {'tag': self.bob.tag}).data['id'], response.data['id'])
        self.auth(self.bob)
        listing = self.client.get('/api/couple-invitations/').data
        self.assertEqual([i['sender']['tag'] for i in listing['received']], [self.alice.tag])
        self.assertEqual(listing['sent'], [])
    def test_accept_rules(self):
        invitation_id = self.invite(self.alice, self.bob)
        # Only the recipient can accept.
        self.assertEqual(self.accept(self.alice, invitation_id).status_code, 404)
        self.assertEqual(self.accept(self.other, invitation_id).status_code, 404)
        Invitation.objects.filter(pk=invitation_id).update(expires_at=timezone.now() - timedelta(seconds=1))
        self.assertEqual(self.accept(self.bob, invitation_id).status_code, 400)
        invitation_id = self.pair()
        self.assertEqual(self.accept(self.bob, invitation_id).status_code, 400)
        self.auth(self.other)
        self.assertEqual(self.client.post('/api/couple-invitations/', {'tag': self.alice.tag}).status_code, 400)
        self.assertEqual(Membership.objects.count(), 2)
    def test_tag_regenerated_when_already_taken(self):
        with patch('users.models.generate_tag', side_effect=['#ZZZZ9999']):
            user = User(username='dup', tag=self.alice.tag)
            user.save()
        self.assertEqual(user.tag, '#ZZZZ9999')
    def test_tag_retried_when_taken_concurrently(self):
        # Simulate another signup claiming the tag between the existence check and the insert.
        real_exists, calls = QuerySet.exists, []
        def racy_exists(qs):
            calls.append(qs)
            return False if len(calls) == 1 else real_exists(qs)
        with patch.object(QuerySet, 'exists', autospec=True, side_effect=racy_exists), patch('users.models.generate_tag', side_effect=['#YYYY8888']):
            user = User(username='racer', tag=self.alice.tag)
            user.save()
        self.assertEqual(user.tag, '#YYYY8888')
        self.assertEqual(User.objects.filter(tag=self.alice.tag).count(), 1)
    def test_other_integrity_errors_not_swallowed(self):
        with self.assertRaises(IntegrityError), transaction.atomic():
            User.objects.create_user(username='alice', password='x')
    def test_decline(self):
        invitation_id = self.invite(self.alice, self.bob)
        self.auth(self.other)
        self.assertEqual(self.client.post(f'/api/couple-invitations/{invitation_id}/decline/').status_code, 404)
        self.auth(self.bob)
        self.assertEqual(self.client.post(f'/api/couple-invitations/{invitation_id}/decline/').status_code, 204)
        self.assertEqual(self.client.get('/api/couple-invitations/').data['received'], [])
        self.assertEqual(self.accept(self.bob, invitation_id).status_code, 400)
        self.assertEqual(self.client.post(f'/api/couple-invitations/{invitation_id}/decline/').status_code, 400)
        self.auth(self.alice)
        self.assertEqual(self.client.get('/api/couple-invitations/').data['sent'], [])
        # The sender can invite again after a decline.
        self.assertNotEqual(self.invite(self.alice, self.bob), invitation_id)
        self.assertFalse(Membership.objects.exists())
    def test_partner_access_comments_and_reactions(self):
        memory = self.setup_memory()
        self.auth(self.alice)
        self.assertEqual(self.client.get(f'/api/memories/{memory.pk}/').status_code, 200)
        self.assertEqual(self.client.post(f'/api/memories/{memory.pk}/comment/', {'text': 'Đẹp quá!'}).status_code, 201)
        self.assertTrue(self.client.post(f'/api/memories/{memory.pk}/react/').data['liked'])
        self.assertFalse(self.client.post(f'/api/memories/{memory.pk}/react/').data['liked'])
        self.assertEqual(self.client.get(f'/api/memories/{memory.pk}/').data['comments'][0]['author_name'], 'Alice')
        data = self.client.get(f'/api/memories/{memory.pk}/').data
        self.assertEqual((data['author'], data['comments'][0]['author']), (self.bob.pk, self.alice.pk))
        self.assertIn('created_at', data)
        self.assertIn('comments', self.client.get('/api/memories/').data[0])  # apps from before: unchanged
        listed = self.client.get('/api/memories/?compact=1').data[0]  # the compact list only counts comments
        self.assertEqual(('comments' in listed, listed['comment_count'], data['comment_count']), (False, 1, 1))
        recent = self.client.get('/api/bootstrap/').data['recent_comments']
        self.assertEqual((recent[0]['text'], recent[0]['memory'], recent[0]['author_name']), ('Đẹp quá!', memory.pk, 'Alice'))
    def test_other_couple_cannot_read_write_or_move_memory(self):
        memory = self.setup_memory()
        third = User.objects.create_user(username='third', password='Str0ng-pass!')
        self.accept(third, self.invite(self.other, third))
        self.assertEqual(self.client.get('/api/memories/').data, [])
        self.assertEqual(self.client.get(f'/api/memories/{memory.pk}/').status_code, 404)
        self.assertEqual(self.client.post('/api/memories/', {'jar': memory.jar_id, 'title': 'intrusion', 'date': '2026-11-15'}).status_code, 400)
        foreign_jar = Jar.objects.create(cabinet=Cabinet.objects.exclude(pk=memory.jar.cabinet_id).get(), name='Other')
        self.auth(self.alice)
        self.assertEqual(self.client.patch(f'/api/memories/{memory.pk}/', {'jar': foreign_jar.pk}).status_code, 400)
        self.assertEqual(self.client.patch(f'/api/memories/{memory.pk}/', {'title': 'Edited'}).status_code, 200)
        self.assertEqual(self.client.patch(f'/api/memories/{memory.pk}/', {'author': self.alice.pk}).status_code, 200)
        memory.refresh_from_db()
        self.assertEqual(memory.author, self.bob)
    @patch('photos.services.storage')
    def test_photo_upload_validation_and_privacy(self, storage):
        memory = self.setup_memory()
        response = self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('bad.png', b'not an image', content_type='image/png')}, format='multipart')
        self.assertEqual(response.status_code, 400)
        data = BytesIO()
        Image.new('RGB', (8,8)).save(data, format='PNG')
        response = self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('photo.png', data.getvalue(), content_type='image/png')}, format='multipart')
        self.assertEqual(response.status_code, 201)
        uploaded = [c.args[2] for c in storage.return_value.upload_fileobj.call_args_list]
        photo_id = response.data['id']
        key = Photo.objects.get(pk=photo_id).object_key
        couple_id = memory.jar.cabinet.couple_id
        self.assertRegex(key, rf'^media/c{couple_id}/{memory.jar_id}/{memory.pk}/[0-9a-f]{{32}}\.png$')
        base = key.rsplit('.', 1)[0]
        self.assertEqual(uploaded, [key, base + '.thumb.jpg', base + '.display.jpg'])  # original + smaller copies
        thumb, display = (Image.open(c.args[0]) for c in storage.return_value.upload_fileobj.call_args_list[1:])
        self.assertEqual((thumb.format, display.format), ('JPEG', 'JPEG'))
        # Three sizes through the authenticated API.
        self.assertEqual((response.data['url'], response.data['thumb_url'], response.data['display_url']),
                         (f'/api/photos/{photo_id}/content/', f'/api/photos/{photo_id}/content/?size=thumb', f'/api/photos/{photo_id}/content/?size=display'))
        other_jar = Jar.objects.create(cabinet=memory.jar.cabinet, name='Moved')
        self.assertEqual(self.client.patch(f'/api/memories/{memory.pk}/', {'jar': other_jar.pk}).status_code, 200)
        moved = Photo.objects.get(pk=photo_id).object_key
        self.assertEqual(moved, f'media/c{couple_id}/{other_jar.pk}/{memory.pk}/' + key.rsplit('/', 1)[-1])
        self.assertEqual(storage.return_value.copy_object.call_count, 3)  # the copies move with it
        self.assertEqual({c.kwargs['Key'] for c in storage.return_value.delete_object.call_args_list}, {key, base + '.thumb.jpg', base + '.display.jpg'})
        storage.return_value.delete_object.reset_mock()
        storage.return_value.get_object.return_value = {'Body': BytesIO(data.getvalue())}
        content = self.client.get(f'/api/photos/{photo_id}/content/')
        self.assertEqual(content.status_code, 200)
        self.assertEqual(b''.join(content.streaming_content), data.getvalue())
        self.assertEqual(content['Content-Type'], 'image/png')
        storage.return_value.get_object.return_value = {'Body': BytesIO(b'small')}
        thumb = self.client.get(f'/api/photos/{photo_id}/content/?size=thumb')
        self.assertEqual((thumb.status_code, thumb['Content-Type']), (200, 'image/jpeg'))
        self.assertEqual(storage.return_value.get_object.call_args.kwargs['Key'], moved.rsplit('.', 1)[0] + '.thumb.jpg')
        self.auth(self.other)
        self.assertEqual(self.client.get(f'/api/photos/{photo_id}/content/').status_code, 400)
        self.auth(self.alice)
        self.assertEqual(self.client.delete(f'/api/photos/{photo_id}/').status_code, 204)
        self.assertEqual(storage.return_value.delete_object.call_count, 3)
    @patch('photos.services.storage')
    def test_media_cdn_urls_and_cookies(self, storage):
        import base64, json
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import padding, rsa
        from photos import cdn
        memory = self.setup_memory()
        couple_id = memory.jar.cabinet.couple_id
        prefix = f'media/c{couple_id}/{memory.jar_id}/{memory.pk}/'
        photo = Photo.objects.create(memory=memory, object_key=prefix + 'a.png', content_type='image/png', variants=True)
        video = Photo.objects.create(memory=memory, object_key=prefix + 'b.mp4', content_type='video/mp4')
        old = Photo.objects.create(memory=memory, object_key=f'{memory.jar_id}/{memory.pk}/c.png', content_type='image/png')
        # CDN off: everything through the API, and no cookies.
        response = self.client.post('/api/photos/access/')
        self.assertEqual(response.data, {'cdn': False})
        self.assertEqual(response.cookies['CloudFront-Policy'].value, '')  # cleared
        key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
        pem = key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
        with override_settings(MEDIA_CDN_KEY_ID='K2TEST', MEDIA_CDN_PRIVATE_KEY=base64.b64encode(pem).decode()):
            items = {p['id']: p for p in self.client.get(f'/api/memories/{memory.pk}/').data['photos']}
            self.assertEqual((items[photo.pk]['url'], items[photo.pk]['thumb_url'], items[photo.pk]['display_url']),
                             (f'/{prefix}a.png', f'/{prefix}a.thumb.jpg', f'/{prefix}a.display.jpg'))
            self.assertEqual(items[video.pk]['stream_url'], f'/{prefix}b.mp4')
            self.assertEqual(items[old.pk]['url'], f'/api/photos/{old.pk}/content/')  # not moved yet: still the API
            response = self.client.post('/api/photos/access/')
            self.assertEqual(response.data, {'cdn': True})
            cookies = response.cookies
            self.assertEqual(cookies['CloudFront-Key-Pair-Id'].value, 'K2TEST')
            for name in cdn.COOKIES:
                self.assertEqual((cookies[name]['path'], cookies[name]['secure'], cookies[name]['httponly']), ('/media/', True, True))
            unsafe = str.maketrans('-_~', '+=/')
            policy = base64.b64decode(cookies['CloudFront-Policy'].value.translate(unsafe))
            statement = json.loads(policy)['Statement'][0]
            self.assertEqual(statement['Resource'], f'https://*/media/c{couple_id}/*')  # only this couple's folder
            self.assertGreater(statement['Condition']['DateLessThan']['AWS:EpochTime'], timezone.now().timestamp() + 6 * 24 * 3600)
            key.public_key().verify(base64.b64decode(cookies['CloudFront-Signature'].value.translate(unsafe)), policy, padding.PKCS1v15(), hashes.SHA1())
            self.auth(self.other)  # not paired: no access
            response = self.client.post('/api/photos/access/')
            self.assertEqual((response.data, response.cookies['CloudFront-Signature'].value), ({'cdn': False}, ''))
            from rest_framework.authtoken.models import Token
            self.client.force_authenticate(None)
            self.client.credentials(HTTP_AUTHORIZATION=f'Token {Token.objects.create(user=self.alice).key}')
            response = self.client.post('/api/auth/logout/')
            self.assertEqual(response.status_code, 204)
            self.assertEqual(response.cookies['CloudFront-Policy'].value, '')  # logout clears them
    @patch('photos.services.storage')
    def test_move_media_to_couple_folders(self, storage):
        memory = self.setup_memory()
        couple_id = memory.jar.cabinet.couple_id
        Photo.objects.create(memory=memory, object_key=f'{memory.jar_id}/{memory.pk}/a.png', content_type='image/png', variants=True)
        Photo.objects.create(memory=memory, object_key=f'media/c{couple_id}/{memory.jar_id}/{memory.pk}/b.png', content_type='image/png')
        out = StringIO()
        call_command('move_media_to_couple_folders', '--dry-run', stdout=out)
        self.assertIn('Would move 1 photos/videos (3 objects)', out.getvalue())
        self.assertEqual(storage.return_value.copy_object.call_count, 0)
        call_command('move_media_to_couple_folders', stdout=StringIO())
        self.assertEqual(sorted(Photo.objects.values_list('object_key', flat=True)),
                         [f'media/c{couple_id}/{memory.jar_id}/{memory.pk}/a.png', f'media/c{couple_id}/{memory.jar_id}/{memory.pk}/b.png'])
        self.assertEqual(storage.return_value.copy_object.call_count, 3)  # original + 2 smaller copies
        self.assertEqual({c.kwargs['Key'] for c in storage.return_value.delete_object.call_args_list},
                         {f'{memory.jar_id}/{memory.pk}/a.png', f'{memory.jar_id}/{memory.pk}/a.thumb.jpg', f'{memory.jar_id}/{memory.pk}/a.display.jpg'})
        out = StringIO()
        call_command('move_media_to_couple_folders', stdout=out)  # nothing left
        self.assertIn('Moved 0 photos/videos', out.getvalue())
    @patch('photos.services.storage')
    def test_heic_upload_is_stored_as_jpeg(self, storage):
        memory = self.setup_memory()
        data = BytesIO()
        Image.new('RGB', (5000, 200), 'red').save(data, format='HEIF')
        response = self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('IMG_0001.HEIC', data.getvalue(), content_type='image/heic')}, format='multipart')
        self.assertEqual(response.status_code, 201)
        photo = Photo.objects.get(pk=response.data['id'])
        self.assertEqual(photo.content_type, 'image/jpeg')
        self.assertRegex(photo.object_key, r'\.jpg$')
        original, thumb, display = storage.return_value.upload_fileobj.call_args_list
        self.assertEqual(original.kwargs['ExtraArgs'], {'ContentType': 'image/jpeg'})
        self.assertEqual((Image.open(original.args[0]).format, Image.open(original.args[0]).width), ('JPEG', 4096))  # downscaled to MAX_SIDE
        self.assertEqual((Image.open(thumb.args[0]).width, Image.open(display.args[0]).width), (400, 1600))
    @patch('photos.services.storage')
    def test_iphone_mpo_jpeg_is_accepted(self, storage):  # JPEG + HDR gain map; Pillow reports MPO
        memory = self.setup_memory()
        data = BytesIO()
        Image.new('RGB', (64, 48), 'red').save(data, format='MPO', save_all=True, append_images=[Image.new('L', (32, 24))])
        self.assertEqual(Image.open(BytesIO(data.getvalue())).format, 'MPO')
        response = self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('IMG_2516.jpeg', data.getvalue(), content_type='image/jpeg')}, format='multipart')
        self.assertEqual(response.status_code, 201)
        self.assertEqual(Photo.objects.get(pk=response.data['id']).content_type, 'image/jpeg')
    def test_memory_location_set_validated_and_cleared(self):
        memory = self.setup_memory()
        url = f'/api/memories/{memory.pk}/'
        response = self.client.patch(url, {'latitude': 11.940419, 'longitude': 108.458313, 'place': 'Hồ Xuân Hương, Đà Lạt'}, format='json')
        self.assertEqual(response.status_code, 200)
        self.assertEqual((response.data['latitude'], response.data['place']), (11.940419, 'Hồ Xuân Hương, Đà Lạt'))
        self.assertEqual(self.client.patch(url, {'latitude': 91}, format='json').status_code, 400)  # out of range
        self.assertEqual(self.client.patch(url, {'longitude': None}, format='json').status_code, 400)  # half a pair
        self.auth(self.bob)  # the partner can move or clear the pin too
        response = self.client.patch(url, {'latitude': None, 'longitude': None}, format='json')
        self.assertEqual((response.status_code, response.data['latitude'], response.data['place']), (200, None, ''))
    @patch('memories.management.commands.backfill_locations.storage')
    def test_backfill_locations_from_photo_exif(self, storage):
        from django.core.management import call_command
        memory = self.setup_memory()
        def jpeg(gps=None):
            exif = Image.Exif()
            if gps:
                exif.get_ifd(0x8825).update(gps)
            data = BytesIO()
            Image.new('RGB', (8, 8)).save(data, format='JPEG', exif=exif)
            return data.getvalue()
        Photo.objects.create(memory=memory, object_key='a.jpg', content_type='image/jpeg')  # no GPS: next photo is used
        Photo.objects.create(memory=memory, object_key='b.jpg', content_type='image/jpeg')
        files = {'a.jpg': jpeg(), 'b.jpg': jpeg({1: 'N', 2: (11.0, 56.0, 25.5), 3: 'E', 4: (108.0, 27.0, 29.9)})}
        storage.return_value.get_object.side_effect = lambda Key, **kw: {'Body': BytesIO(files[Key])}
        call_command('backfill_locations', stdout=StringIO())
        memory.refresh_from_db()
        self.assertAlmostEqual(memory.latitude, 11.940417, places=5)
        self.assertAlmostEqual(memory.longitude, 108.458306, places=5)
        self.assertAlmostEqual(Photo.objects.get(object_key='b.jpg').latitude, 11.940417, places=5)  # the photo's own spot
        self.assertIsNone(Photo.objects.get(object_key='a.jpg').latitude)
    @patch('photos.services.storage')
    def test_memory_photos_keep_their_own_places(self, storage):
        # One memory, photos from two places: the browser sends each photo's GPS (read before it
        # re-encodes); without it the server reads the photo's own EXIF.
        memory = self.setup_memory()
        def jpeg(gps=None):
            exif = Image.Exif()
            if gps:
                exif.get_ifd(0x8825).update(gps)
            data = BytesIO()
            Image.new('RGB', (8, 8)).save(data, format='JPEG', exif=exif)
            return data.getvalue()
        sent = self.client.post('/api/photos/stage/', {'file': SimpleUploadedFile('a.jpg', jpeg(), content_type='image/jpeg'), 'latitude': 11.94, 'longitude': 108.45, 'place': 'Đà Lạt'}, format='multipart')
        exif = self.client.post('/api/photos/stage/', {'file': SimpleUploadedFile('b.jpg', jpeg({1: 'N', 2: (21.0, 1.0, 43.0), 3: 'E', 4: (105.0, 51.0, 8.0)}), content_type='image/jpeg')}, format='multipart')
        none = self.client.post('/api/photos/stage/', {'file': SimpleUploadedFile('c.jpg', jpeg(), content_type='image/jpeg')}, format='multipart')
        self.assertEqual(self.client.post('/api/photos/stage/', {'file': SimpleUploadedFile('d.jpg', jpeg(), content_type='image/jpeg'), 'latitude': 10}, format='multipart').status_code, 400)
        response = self.client.post('/api/memories/', {'jar': memory.jar_id, 'title': 'Xuyên Việt', 'date': '2026-11-20', 'staged_photos': [sent.data['token'], exif.data['token'], none.data['token']]}, format='json')
        self.assertEqual(response.status_code, 201)
        places = [(p['latitude'], p['longitude'], p['place']) for p in sorted(response.data['photos'], key=lambda p: p['id'])]
        self.assertEqual(places[0], (11.94, 108.45, 'Đà Lạt'))
        self.assertEqual((places[1][0], round(places[1][1], 4)), (21.028611, 105.8522))
        self.assertEqual(places[2], (None, None, ''))
        added = self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('e.jpg', jpeg(), content_type='image/jpeg'), 'latitude': 16.05, 'longitude': 108.2, 'place': 'Đà Nẵng'}, format='multipart')
        self.assertEqual((added.status_code, added.data['place']), (201, 'Đà Nẵng'))
    @patch('photos.management.commands.make_photo_variants.storage')
    def test_make_photo_variants_for_existing_photos(self, storage):
        from django.core.management import call_command
        memory = self.setup_memory()
        data = BytesIO()
        Image.new('RGB', (3000, 2000), 'green').save(data, format='JPEG')
        old = Photo.objects.create(memory=memory, object_key='1/1/old.jpg', content_type='image/jpeg')
        video = Photo.objects.create(memory=memory, object_key='1/1/clip.mp4', content_type='video/mp4')
        storage.return_value.get_object.return_value = {'Body': BytesIO(data.getvalue())}
        call_command('make_photo_variants', stdout=StringIO())
        old.refresh_from_db(); video.refresh_from_db()
        self.assertEqual((old.variants, video.variants), (True, False))  # videos have no copies
        keys = {c.args[2]: Image.open(c.args[0]).size for c in storage.return_value.upload_fileobj.call_args_list}
        self.assertEqual(keys, {'1/1/old.thumb.jpg': (400, 267), '1/1/old.display.jpg': (1600, 1067)})
    @patch('photos.services.storage')
    def test_memory_created_only_with_all_staged_photos(self, storage):
        self.pair()
        cabinet = Cabinet.objects.get()
        jar = self.client.post('/api/jars/', {'cabinet': cabinet.pk, 'name': 'Du lịch'}).data['id']
        data = BytesIO()
        Image.new('RGB', (8, 8)).save(data, format='PNG')
        tokens = []
        for i in range(2):
            response = self.client.post('/api/photos/stage/', {'file': SimpleUploadedFile(f'{i}.png', data.getvalue(), content_type='image/png')}, format='multipart')
            self.assertEqual(response.status_code, 201)
            tokens.append(response.data['token'])
        staged = [c.args[2] for c in storage.return_value.upload_fileobj.call_args_list]
        self.assertEqual(len(staged), 6)  # 2 photos x (original, thumb, display)
        self.assertTrue(all(k.startswith('staging/') for k in staged))
        self.assertFalse(Memory.objects.exists())  # nothing saved yet
        body = {'jar': jar, 'title': 'Đà Lạt', 'date': '2026-11-19', 'staged_photos': tokens}
        # A tampered token is rejected and no memory is created.
        response = self.client.post('/api/memories/', {**body, 'staged_photos': [tokens[0], tokens[1] + 'x']}, format='json')
        self.assertEqual(response.status_code, 400)
        self.assertFalse(Memory.objects.exists())
        # Storage failing mid-way rolls the memory back and removes the copies made so far.
        storage.return_value.copy_object.side_effect = [None, RuntimeError('s3 down')]
        with self.assertRaises(RuntimeError):
            self.client.post('/api/memories/', body, format='json')
        self.assertFalse(Memory.objects.exists())
        self.assertFalse(Photo.objects.exists())
        self.assertEqual(storage.return_value.delete_object.call_count, 1)  # the one copy made before the failure
        storage.return_value.copy_object.side_effect = None
        storage.return_value.delete_object.reset_mock()
        with self.captureOnCommitCallbacks(execute=True):
            response = self.client.post('/api/memories/', body, format='json')
        self.assertEqual(response.status_code, 201)
        memory = Memory.objects.get()
        self.assertEqual(len(response.data['photos']), 2)
        for photo in memory.photos.all():
            self.assertRegex(photo.object_key, rf'^media/c{memory.jar.cabinet.couple_id}/{jar}/{memory.pk}/[0-9a-f]{{32}}\.png$')
        deleted = {c.kwargs['Key'] for c in storage.return_value.delete_object.call_args_list}
        self.assertEqual(deleted, set(staged))  # staged originals and copies removed after commit
        self.assertTrue(all(p.variants for p in memory.photos.all()))
        # Tokens are bound to the uploader.
        self.auth(self.other)
        self.assertEqual(self.client.post('/api/photos/stage/', {'file': SimpleUploadedFile('x.png', data.getvalue(), content_type='image/png')}, format='multipart').status_code, 400)  # not paired
    @patch('photos.services.storage')
    def test_video_upload_stream_and_delete(self, storage):
        from botocore.exceptions import ClientError
        memory = self.setup_memory()
        mp4 = b'\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom' + b'\x00' * 64
        mov = b'\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ' + b'\x00' * 64
        for name, data, ctype, ext in [('clip.mp4', mp4, 'video/mp4', 'mp4'), ('IMG_0001.MOV', mov, 'video/quicktime', 'mov')]:
            response = self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile(name, data, content_type='application/octet-stream')}, format='multipart')
            self.assertEqual(response.status_code, 201, response.data)
            self.assertEqual(response.data['kind'], 'video')
            photo = Photo.objects.get(pk=response.data['id'])
            self.assertEqual(photo.content_type, ctype)
            self.assertTrue(photo.object_key.endswith('.' + ext))
            self.assertEqual(storage.return_value.upload_fileobj.call_args.kwargs['ExtraArgs'], {'ContentType': ctype})
        # Random bytes are still rejected; a HEIF brand is never mistaken for video.
        self.assertEqual(self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('x.mp4', b'not a video at all', content_type='video/mp4')}, format='multipart').status_code, 400)
        self.assertEqual(self.client.post('/api/photos/', {'memory': memory.pk, 'file': SimpleUploadedFile('x.heic', b'\x00\x00\x00\x18ftypheic' + b'\x00' * 40, content_type='image/heic')}, format='multipart').status_code, 400)
        # Streaming: signed link, Range support, no API token needed.
        url = self.client.get(f'/api/memories/{memory.pk}/').data['photos'][0]['stream_url']
        self.assertIn('/stream/?sig=', url)
        self.client.force_authenticate(None)
        body = MagicMock(); body.iter_chunks.return_value = [b'ab']
        storage.return_value.get_object.return_value = {'Body': body, 'ContentLength': 2, 'ContentRange': 'bytes 0-1/90'}
        response = self.client.get(url, HTTP_RANGE='bytes=0-1')
        self.assertEqual(response.status_code, 206)
        self.assertEqual((response['Content-Range'], response['Content-Length'], response['Accept-Ranges']), ('bytes 0-1/90', '2', 'bytes'))
        self.assertEqual(b''.join(response.streaming_content), b'ab')
        self.assertEqual(storage.return_value.get_object.call_args.kwargs['Range'], 'bytes=0-1')
        storage.return_value.get_object.return_value = {'Body': body, 'ContentLength': 90}
        self.assertEqual(self.client.get(url).status_code, 200)
        self.assertNotIn('Range', storage.return_value.get_object.call_args.kwargs)
        storage.return_value.get_object.side_effect = ClientError({'Error': {'Code': 'InvalidRange'}}, 'GetObject')
        self.assertEqual(self.client.get(url, HTTP_RANGE='bytes=999-').status_code, 416)
        storage.return_value.get_object.side_effect = None
        self.assertEqual(self.client.get(url.split('?')[0] + '?sig=forged').status_code, 403)
        image = Photo.objects.create(memory=memory, object_key='x/y/z.jpg', content_type='image/jpeg')
        from photos.services import stream_url
        self.assertEqual(self.client.get(stream_url(image)).status_code, 404)  # images aren't streamed
        # Either partner can delete a video.
        partner = self.bob if memory.author == self.alice else self.alice
        self.auth(partner)
        video_id = Photo.objects.filter(content_type__startswith='video/').first().pk
        self.assertEqual(self.client.delete(f'/api/photos/{video_id}/').status_code, 204)
        self.assertFalse(Photo.objects.filter(pk=video_id).exists())
    def test_couple_dates_validated(self):
        self.pair()
        url = f"/api/couples/{Membership.objects.get(user=self.bob).couple_id}/"
        response = self.client.patch(url, {'met_on': '2023-11-23', 'dating_since': '2024-02-14'}, format='json')
        self.assertEqual((response.status_code, response.data['met_on'], response.data['dating_since']), (200, '2023-11-23', '2024-02-14'))
        self.assertEqual(self.client.patch(url, {'dating_since': '2023-01-01'}, format='json').status_code, 400)  # before meeting
        future = (timezone.localdate() + timedelta(days=1)).isoformat()
        self.assertEqual(self.client.patch(url, {'met_on': future}, format='json').status_code, 400)
        self.auth(self.alice)  # either partner can change them
        self.assertEqual(self.client.patch(url, {'met_on': None}, format='json').data['met_on'], None)
    def test_quiz_ask_answer_points_and_streak(self):
        from couples.models import Couple
        from quizzes.models import Answer, Question
        from quizzes.services import streaks
        self.pair()
        self.auth(self.alice)
        bad = self.client.post('/api/quiz-questions/', {'text': 'Màu mình thích?', 'choices': ['Đỏ', 'đỏ'], 'correct': 0}, format='json')
        self.assertEqual(bad.status_code, 400)  # duplicate choices
        self.assertEqual(self.client.post('/api/quiz-questions/', {'text': 'Màu?', 'choices': ['Đỏ', 'Xanh'], 'correct': 2}, format='json').status_code, 400)
        q = self.client.post('/api/quiz-questions/', {'text': 'Màu mình thích?', 'choices': ['Đỏ', 'Xanh', 'Tím'], 'correct': 2}, format='json')
        self.assertEqual((q.status_code, q.data['author'], q.data['correct']), (201, self.alice.id, 2))
        url = f"/api/quiz-questions/{q.data['id']}/"
        self.assertEqual(self.client.post(url + 'answer/', {'choice': 2}, format='json').status_code, 403)  # not your own
        self.auth(self.bob)
        self.assertIsNone(self.client.get(url).data['correct'])  # hidden until answered
        self.assertEqual(self.client.delete(url).status_code, 403)  # only the author deletes
        response = self.client.post(url + 'answer/', {'choice': 1}, format='json')
        self.assertEqual(response.status_code, 200)
        self.assertEqual((response.data['question']['correct'], response.data['question']['answer']['correct'], response.data['points'], response.data['streak']), (2, False, 2, 1))
        self.assertEqual(self.client.post(url + 'answer/', {'choice': 2}, format='json').status_code, 400)  # only once
        couple = Couple.objects.get()
        self.assertEqual(couple.points_earned, 2)
        self.assertEqual(self.client.patch(f'/api/couples/{couple.pk}/', {'points_earned': 999}, format='json').data['points_earned'], 2)  # read-only
        self.auth(self.alice)
        self.assertEqual(self.client.delete(url).status_code, 400)  # answered: kept as history
        # Streak: days with any answer, by either partner.
        today = timezone.localdate()
        def answered(days_ago):
            question = Question.objects.create(couple=couple, author=self.alice, text='?', choices=['a', 'b'], correct=0)
            Answer.objects.create(question=question, user=self.bob, choice=0, answered_on=today - timedelta(days=days_ago))
        couple.refresh_from_db()
        self.assertEqual((couple.quiz_streak_run, couple.quiz_streak_best, couple.quiz_streak_day), (1, 1, today))  # stored as answered
        for days_ago in (1, 2, 5, 6, 7, 8):  # plus today's answer above
            answered(days_ago)
        from quizzes.services import recompute_streak
        recompute_streak(couple)  # answers made directly above: rebuild the stored streak from them
        self.assertEqual(streaks(couple), (3, 4))
        self.assertEqual(streaks(couple, today + timedelta(days=1)), (3, 4))  # still alive until the day ends
        self.assertEqual(streaks(couple, today + timedelta(days=2)), (0, 4))
        data = self.client.get('/api/couples/').data[0]
        self.assertEqual((data['quiz_streak'], data['quiz_max_streak']), (3, 4))
        self.auth(self.other)  # not in this couple: can't see or answer it
        self.assertIn(self.client.get(url).status_code, (400, 404))
        self.assertIn(self.client.post(url + 'answer/', {'choice': 0}, format='json').status_code, (400, 404))
    @patch('photos.services.storage')
    def test_avatar_upload_square_private_and_remove(self, storage):
        self.pair()
        self.auth(self.alice)
        data = BytesIO()
        Image.new('RGB', (1200, 800), 'blue').save(data, format='HEIF')  # any supported photo, here HEIC
        response = self.client.post('/api/users/me/avatar/', {'file': SimpleUploadedFile('me.heic', data.getvalue())}, format='multipart')
        self.assertEqual(response.status_code, 200)
        url = response.data['avatar_url']
        self.assertRegex(url, rf'^/api/users/{self.alice.id}/avatar/\?v=[0-9a-f]{{32}}$')
        fileobj, _, key = storage.return_value.upload_fileobj.call_args.args
        self.assertEqual(Image.open(fileobj).size, (512, 512))  # center-cropped square JPEG
        self.assertTrue(key.startswith(f'avatars/{self.alice.id}/'))
        bad = self.client.post('/api/users/me/avatar/', {'file': SimpleUploadedFile('x.png', b'not an image')}, format='multipart')
        self.assertEqual(bad.status_code, 400)
        storage.return_value.get_object.return_value = {'Body': BytesIO(b'jpeg-bytes')}
        self.auth(self.bob)  # the partner sees it (in the couple's member list too)
        self.assertEqual(self.client.get('/api/couples/').data[0]['members'][0]['avatar_url'] or self.client.get('/api/couples/').data[0]['members'][1]['avatar_url'], url)
        self.assertEqual(self.client.get(url).status_code, 200)
        self.auth(self.other)  # nobody else does
        self.assertEqual(self.client.get(url).status_code, 404)
        self.auth(self.alice)  # back to the character art; the old file is deleted
        response = self.client.delete('/api/users/me/avatar/')
        self.assertIsNone(response.data['avatar_url'])
        storage.return_value.delete_object.assert_called_once_with(Bucket=ANY, Key=key)
    def test_shop_points_buy_and_theme(self):
        from couples.models import Couple
        memory = self.setup_memory()  # 1 memory = 10 points
        couple = Couple.objects.get()
        shop = self.client.get('/api/shop/').data
        self.assertEqual((shop['earned'], shop['spent'], shop['balance']), (10, 0, 10))
        self.assertEqual([(i['id'], i['price'], i['owned']) for i in shop['items']], [('theme_pink', 50, False), ('pet_cat', 50, False), ('pet_ragdog', 300, False)])
        self.assertEqual(self.client.post('/api/shop/theme_pink/buy/').status_code, 400)  # not enough points
        self.assertEqual(self.client.patch('/api/users/me/', {'theme': 'pink'}, format='json').status_code, 400)  # not owned
        couple.points_earned += 42  # e.g. 21 quiz answers
        couple.save(update_fields=['points_earned'])
        response = self.client.post('/api/shop/theme_pink/buy/')
        self.assertEqual((response.status_code, response.data['spent'], response.data['balance'], response.data['items'][0]['owned']), (201, 50, 2, True))
        self.assertEqual(self.client.post('/api/shop/theme_pink/buy/').status_code, 400)  # bought once per couple
        self.assertEqual(self.client.post('/api/shop/cat/buy/').status_code, 404)
        couple.refresh_from_db()
        self.assertEqual((couple.points_earned, couple.points_spent), (52, 50))  # buying never takes points from the pet
        self.auth(self.bob)  # the partner owns it too and picks their own theme
        self.assertEqual(self.client.get('/api/shop/').data['balance'], 2)
        self.assertEqual(self.client.patch('/api/users/me/', {'theme': 'pink'}, format='json').data['theme'], 'pink')
        self.assertEqual(self.client.patch('/api/users/me/', {'theme': 'ocean'}, format='json').status_code, 400)
        # Items live in the shop table: a new one shows up; one taken off sale can't be bought but stays owned.
        from shop.models import ShopItem
        ShopItem.objects.create(key='theme_mint', kind='theme', name='Bạc hà', price=1, position=5)
        self.assertEqual(self.client.get('/api/shop/').data['items'][0]['id'], 'theme_mint')
        ShopItem.objects.filter(key__in=['theme_mint', 'theme_pink']).update(active=False)
        ids = [i['id'] for i in self.client.get('/api/shop/').data['items']]
        self.assertEqual(ids, ['theme_pink', 'pet_cat', 'pet_ragdog'])  # mint gone, pink still listed as owned
        self.assertEqual(self.client.post('/api/shop/theme_mint/buy/').status_code, 404)
        self.assertEqual(self.client.patch('/api/users/me/', {'theme': 'pink'}, format='json').data['theme'], 'pink')
        self.auth(self.alice)
        self.assertEqual(self.client.get('/api/users/me/').data['theme'], '')
    def test_buy_cat_and_switch_pet_type(self):
        from couples.models import Couple
        self.pair()
        couple = Couple.objects.get()
        couple_id = couple.id
        self.auth(self.alice)
        self.assertEqual(self.client.get(f'/api/couples/{couple_id}/').data['pet_type'], 'dog')
        response = self.client.patch(f'/api/couples/{couple_id}/', {'pet_type': 'cat'}, format='json')
        self.assertEqual(response.status_code, 400)  # not bought yet
        self.assertIn('pet_type', response.data)
        couple.points_earned = 60
        couple.save(update_fields=['points_earned'])
        self.assertEqual(self.client.post('/api/shop/pet_cat/buy/').status_code, 201)
        response = self.client.patch(f'/api/couples/{couple_id}/', {'pet_type': 'cat'}, format='json')
        self.assertEqual((response.status_code, response.data['pet_type'], response.data['pet_name']), (200, 'cat', 'Bờm'))
        couple.refresh_from_db()
        self.assertEqual((couple.points_earned, couple.points_spent), (60, 50))  # growth is kept
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_type': 'dog'}, format='json').data['pet_type'], 'dog')
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_type': 'fish'}, format='json').status_code, 400)
    def test_points_follow_memories(self):
        from couples.models import Couple
        memory = self.setup_memory()
        couple = Couple.objects.get()
        self.assertEqual((couple.points_earned, self.client.get('/api/shop/').data['earned']), (10, 10))
        jar = memory.jar
        memory2 = Memory.objects.create(jar=jar, author=self.alice, title='Hai', date='2026-11-02')
        couple.refresh_from_db()
        self.assertEqual(couple.points_earned, 20)
        memory2.delete()  # a deleted memory takes its points back
        couple.refresh_from_db()
        self.assertEqual(couple.points_earned, 10)
        Memory.objects.create(jar=jar, author=self.alice, title='Ba', date='2026-11-03')
        jar.delete()  # deleting a jar deletes its memories, and their points
        couple.refresh_from_db()
        self.assertEqual(couple.points_earned, 0)
    def test_daily_points_limit(self):
        from datetime import timedelta
        from django.utils import timezone
        from couples.models import Couple, DailyPoints
        today = timezone.localdate()
        memory = self.setup_memory()  # pairing and making a jar earn nothing; the memory +10 today
        couple = Couple.objects.get()
        self.assertEqual(list(DailyPoints.objects.values_list('day', 'limit', 'earned')), [(today, 100, 10)])
        self.assertEqual(memory.points_awarded, 10)
        DailyPoints.objects.filter(couple=couple, day=today).update(earned=95)  # almost at the limit
        jar = memory.jar
        partial = Memory.objects.create(jar=jar, author=self.alice, title='5', date='2026-11-02')
        nothing = Memory.objects.create(jar=jar, author=self.alice, title='0', date='2026-11-02')
        couple.refresh_from_db()
        self.assertEqual((partial.points_awarded, nothing.points_awarded, couple.points_earned), (5, 0, 15))
        self.assertEqual(DailyPoints.objects.get(couple=couple, day=today).earned, 100)
        data = self.client.get(f'/api/couples/{couple.pk}/').data
        self.assertEqual((data['points_today'], data['daily_points_limit']), (100, 100))
        nothing.delete()  # earned nothing: takes nothing back
        couple.refresh_from_db()
        self.assertEqual((couple.points_earned, DailyPoints.objects.get(day=today).earned), (15, 100))
        partial.delete()  # earned 5 today: the 5 come back to today's allowance
        couple.refresh_from_db()
        self.assertEqual((couple.points_earned, DailyPoints.objects.get(day=today).earned), (10, 95))
        DailyPoints.objects.filter(day=today).update(day=today - timedelta(days=1), earned=100)  # as if that was yesterday
        fresh = Memory.objects.create(jar=jar, author=self.alice, title='mới', date='2026-11-03')
        couple.refresh_from_db()
        self.assertEqual((fresh.points_awarded, couple.points_earned), (10, 20))
        self.assertEqual(list(DailyPoints.objects.values_list('day', 'earned')), [(today, 10), (today - timedelta(days=1), 100)])  # a new row for the new day
        self.assertEqual(self.client.get(f'/api/couples/{couple.pk}/').data['points_today'], 10)
    def test_rename_jar(self):
        memory = self.setup_memory()
        jar = memory.jar
        self.auth(self.bob)  # either partner
        response = self.client.patch(f'/api/jars/{jar.pk}/', {'name': 'Mém nhém chúi'}, format='json')
        self.assertEqual((response.status_code, response.data['name'], response.data['emoji']), (200, 'Mém nhém chúi', jar.emoji))
        self.assertEqual(self.client.patch(f'/api/jars/{jar.pk}/', {'name': ''}, format='json').status_code, 400)
        self.auth(self.other)
        self.assertIn(self.client.patch(f'/api/jars/{jar.pk}/', {'name': 'Hacked'}, format='json').status_code, (400, 404))  # not their jar
        jar.refresh_from_db()
        self.assertEqual(jar.name, 'Mém nhém chúi')
    def test_memory_list_query_count_does_not_grow(self):
        # The memory list loads photos, comments and reactions up front: a fixed number of queries, however many memories.
        from django.db import connection
        from django.test.utils import CaptureQueriesContext
        memory = self.setup_memory()
        def count():
            with CaptureQueriesContext(connection) as ctx:
                self.assertEqual(self.client.get('/api/memories/').status_code, 200)
            return len(ctx)
        def add(n):
            for i in range(n):
                m = Memory.objects.create(jar=memory.jar, author=self.alice, title=str(i), date='2026-11-01')
                Comment.objects.create(memory=m, author=self.bob, text='hi')
                Reaction.objects.create(memory=m, author=self.bob)
        add(1)
        before = count()
        add(10)
        self.assertEqual(count(), before)
        self.assertEqual(self.client.get('/api/memories/').data[0]['liked'] in (True, False), True)
    def test_stored_streak_rules(self):
        from datetime import date
        from couples.models import Couple, current_streak
        from quizzes.services import extend_streak
        self.pair()
        couple = Couple.objects.get()
        for day in (date(2026, 11, 1), date(2026, 11, 2), date(2026, 11, 2), date(2026, 11, 3)):  # same day twice counts once
            extend_streak(couple.pk, day)
        couple.refresh_from_db()
        self.assertEqual(current_streak(couple, date(2026, 11, 4)), (3, 3))  # alive through the next day
        self.assertEqual(current_streak(couple, date(2026, 11, 5)), (0, 3))
        extend_streak(couple.pk, date(2026, 11, 6))  # after a gap: starts over, the record stays
        couple.refresh_from_db()
        self.assertEqual(current_streak(couple, date(2026, 11, 6)), (1, 3))
    def test_json_responses_and_request_cache(self):
        self.client.force_authenticate(None)
        response = self.client.post('/api/auth/register/', {}, format='json')  # lazy translated messages
        self.assertEqual((response.status_code, response['Content-Type']), (400, 'application/json'))
        self.assertIsInstance(response.json()['username'][0], str)
        self.pair()  # pairing after an unpaired request: the couple cache is per request, nothing stale
        self.auth(self.alice)
        self.assertEqual(self.client.get('/api/bootstrap/').status_code, 200)
    def test_memory_list_filters_and_compact_shape(self):
        from couples.models import Couple
        from jars.models import Jar
        memory = self.setup_memory()  # 2026-11-15, in jar "Hẹn hò"
        jar, other_jar = memory.jar, Jar.objects.create(cabinet=memory.jar.cabinet, name='Du lịch', emoji='✈️')
        old = Memory.objects.create(jar=other_jar, author=self.alice, title='Năm ngoái', date='2025-11-15', emoji='🌲')
        pinned = Memory.objects.create(jar=jar, author=self.alice, title='Có ghim', date='2026-10-01', latitude=21.0, longitude=105.8, emoji='☕')
        snap = Memory.objects.create(jar=other_jar, author=self.bob, title='Ảnh có GPS', date='2026-09-01')
        Photo.objects.create(memory=snap, object_key=f'media/c1/p/{"b" * 32}.jpg', content_type='image/jpeg', latitude=10.7, longitude=106.6)
        ids = lambda q: [m['id'] for m in self.client.get(f'/api/memories/?compact=1&{q}').data]
        self.assertEqual(ids(''), [memory.pk, pinned.pk, snap.pk, old.pk])  # newest date first
        self.assertEqual(ids(f'jar={other_jar.pk}'), [snap.pk, old.pk])
        self.assertEqual(ids('from=2026-09-15&to=2026-10-31'), [pinned.pk])
        self.assertEqual(ids('dates=2025-11-15,2024-11-15'), [old.pk])  # on this day
        self.assertEqual(ids('located=1'), [pinned.pk, snap.pk])
        self.assertEqual(ids(f'ids={old.pk},{pinned.pk}'), [pinned.pk, old.pk])
        self.assertEqual(ids('recent=2'), [snap.pk, pinned.pk])  # the latest added
        self.assertEqual(ids('located=1&limit=1'), [pinned.pk])
        for bad in ('jar=x', 'from=2026-13-40', 'limit=0', 'recent=999'):
            self.assertEqual(self.client.get(f'/api/memories/?compact=1&{bad}').status_code, 400, bad)
        photo = self.client.get(f'/api/memories/?compact=1&ids={snap.pk}').data[0]['photos'][0]
        self.assertEqual(sorted(set(photo) & {'url', 'full_url', 'memory', 'thumb_url', 'display_url'}), ['display_url', 'thumb_url'])
        full = self.client.get(f'/api/memories/{snap.pk}/').data['photos'][0]  # the memory alone has everything
        self.assertTrue({'url', 'full_url'} <= set(full))
        couple = self.client.get('/api/couples/').json()[0]  # as sent (dates as text)
        self.assertEqual((couple['memory_count'], couple['first_memory_date'], couple['last_memory_date']), (4, '2025-11-15', '2026-11-15'))
        self.assertIsNotNone(couple['last_memory_at'])
        jars = {j['id']: j for j in self.client.get('/api/jars/').data}
        self.assertEqual((jars[jar.pk]['memory_count'], jars[jar.pk]['emojis']), (2, [memory.emoji, '☕']))
        self.assertEqual((jars[other_jar.pk]['memory_count'], jars[other_jar.pk]['emojis']), (2, ['❤️', '🌲']))
        boot = self.client.get('/api/bootstrap/?memories=recent').data
        self.assertNotIn('memories', boot)
        self.assertEqual([m['id'] for m in boot['recent_memories']], [snap.pk, pinned.pk, old.pk, memory.pk])
        self.assertNotIn('comments', boot['recent_memories'][0])
        self.assertEqual(len(self.client.get('/api/bootstrap/').data['memories']), 4)  # apps from before
    def test_password_hashing_600k_and_old_hashes(self):
        from django.contrib.auth.hashers import check_password, make_password
        from django.contrib.auth.hashers import PBKDF2PasswordHasher as Django1M
        self.assertTrue(make_password('LoadTest!2026x').startswith('pbkdf2_sha256$600000$'))
        old = Django1M().encode('Old!pass2026', Django1M().salt())  # made before this change
        self.assertTrue(old.startswith('pbkdf2_sha256$1000000$'))
        user = User.objects.create_user('legacy', password='x-temp-123456')
        user.password = old
        user.save(update_fields=['password'])
        self.assertTrue(self.client.post('/api/auth/login/', {'username': 'legacy', 'password': 'Old!pass2026'}, format='json').status_code in (200, 201))
        user.refresh_from_db()
        self.assertTrue(user.password.startswith('pbkdf2_sha256$600000$'))  # re-hashed on login
        self.assertTrue(check_password('Old!pass2026', user.password))
    def test_pick_pet_mood(self):
        self.pair()
        couple_id = Membership.objects.get(user=self.alice).couple_id
        self.auth(self.alice)
        self.assertEqual(self.client.get(f'/api/couples/{couple_id}/').data['pet_mood'], '')
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_mood': 'shy'}, format='json').data['pet_mood'], 'shy')
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_mood': 'angry'}, format='json').status_code, 400)
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_mood': ''}, format='json').data['pet_mood'], '')
    def test_rename_pet_and_change_type(self):
        self.pair()
        couple_id = Membership.objects.get(user=self.alice).couple_id
        self.auth(self.alice)
        response = self.client.patch(f'/api/couples/{couple_id}/', {'pet_name': 'Mochi'})
        self.assertEqual(response.status_code, 200)
        self.assertEqual((response.data['pet_name'], response.data['pet_type']), ('Mochi', 'dog'))
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_type': 'capybara'}).status_code, 400)  # not bought
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_type': 'dragon'}).status_code, 400)
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_name': '  '}, format='json').status_code, 400)
        self.assertEqual(self.client.get(f'/api/couples/{couple_id}/').data['pet_name'], 'Mochi')
        self.assertEqual(self.client.delete(f'/api/couples/{couple_id}/').status_code, 405)
        self.auth(self.other)
        self.assertEqual(self.client.patch(f'/api/couples/{couple_id}/', {'pet_name': 'Hacked'}).status_code, 404)
    def test_health_probes_skip_auth_and_throttling(self):
        for _ in range(70):  # more than the 60/hour anonymous limit
            self.assertEqual(self.client.get('/api/healthz/').status_code, 200)
        self.assertEqual(self.client.get('/api/readyz/').status_code, 200)
    def test_anonymous_denied(self):
        for endpoint in ['couples/', 'cabinets/', 'jars/', 'memories/', 'users/me/']:
            self.assertEqual(self.client.get('/api/' + endpoint).status_code, 401)

def jpeg_bytes(size=(1200, 900)):
    from PIL import Image
    buffer = io.BytesIO()
    Image.new('RGB', size, (200, 150, 120)).save(buffer, 'JPEG')
    return buffer.getvalue()

def fake_s3(objects):
    """A MagicMock S3 client whose get_object serves `objects` ({key: bytes}), honouring Range."""
    client = MagicMock()
    client.create_multipart_upload.return_value = {'UploadId': 'up-1'}
    def get_object(Bucket, Key, Range=None):
        if Key not in objects:  # like S3: a missing object is an error response
            from botocore.exceptions import ClientError
            raise ClientError({'Error': {'Code': 'NoSuchKey', 'Message': 'missing'}}, 'GetObject')
        data = objects[Key]
        if Range:
            start, end = (int(n) for n in Range.removeprefix('bytes=').split('-'))
            return {'Body': io.BytesIO(data[start:end + 1]), 'ContentRange': f'bytes {start}-{end}/{len(data)}'}
        return {'Body': io.BytesIO(data)}
    client.get_object.side_effect = get_object
    return client

class DirectUploadTests(APITestCase):
    """Browser -> S3 uploads (photos/uploads.py): the backend only signs, checks and records."""
    def setUp(self):
        self.alice = User.objects.create_user('alice', password='pw-alice-123')
        self.bob = User.objects.create_user('bob', password='pw-bob-123')
        self.other = User.objects.create_user('eve', password='pw-eve-123')
        from couples.models import Couple, Membership
        self.couple = Couple.objects.create()
        Membership.objects.create(user=self.alice, couple=self.couple)
        Membership.objects.create(user=self.bob, couple=self.couple)
        Membership.objects.create(user=self.other, couple=Couple.objects.create())
        self.client.force_authenticate(self.alice)
        cabinet = Cabinet.objects.create(couple=self.couple, year=2026)
        from jars.models import Jar
        self.jar = Jar.objects.create(cabinet=cabinet, name='Hẹn hò')

    def start(self, content_type='image/jpeg', size=10 * 1024 * 1024, **extra):
        return self.client.post('/api/uploads/', {'content_type': content_type, 'size': size, **extra}, format='json')

    @patch('photos.uploads.storage')
    def test_start_signs_parts_in_the_couple_folder(self, storage):
        storage.return_value = fake_s3({})
        response = self.start()
        self.assertEqual((response.status_code, len(response.data['parts'])), (201, 2))  # 10 MB = 2 parts of 8 MB
        photo = Photo.objects.get()
        self.assertRegex(photo.object_key, rf'^media/c{self.couple.pk}/p/[0-9a-f]{{32}}\.jpg$')
        self.assertEqual((photo.status, photo.memory, photo.upload_id, photo.uploaded_by), ('uploading', None, 'up-1', self.alice))
        self.assertIn('uploadId=up-1', response.data['parts'][1]['url'])
        self.assertIn('partNumber=2', response.data['parts'][1]['url'])
        self.assertEqual(self.start(content_type='application/pdf').status_code, 400)
        self.assertEqual(self.start(size=81 * 1024 * 1024).status_code, 400)  # images up to 80 MB
        self.assertEqual(self.start(content_type='video/mp4', size=150 * 1024 * 1024).status_code, 201)  # videos up to 200 MB
        fresh = self.client.post(f'/api/uploads/{photo.pk}/parts/', {'numbers': [2]}, format='json')
        self.assertEqual([p['number'] for p in fresh.data['parts']], [2])
        self.client.force_authenticate(self.other)  # another couple can't touch it
        self.assertEqual(self.client.post(f'/api/uploads/{photo.pk}/parts/', {'numbers': [1]}, format='json').status_code, 404)

    @patch('photos.uploads.storage')
    def test_complete_checks_the_file_and_makes_webp_copies(self, storage):
        objects = {}
        storage.return_value = s3 = fake_s3(objects)
        self.start(latitude=21.03, longitude=105.85, place='Hà Nội')
        photo = Photo.objects.get()
        objects[photo.object_key] = jpeg_bytes()
        response = self.client.post(f'/api/uploads/{photo.pk}/complete/', {'parts': [{'number': 2, 'etag': '"b"'}, {'number': 1, 'etag': '"a"'}]}, format='json')
        self.assertEqual(response.status_code, 200)
        s3.complete_multipart_upload.assert_called_once_with(Bucket=ANY, Key=photo.object_key, UploadId='up-1',
            MultipartUpload={'Parts': [{'PartNumber': 1, 'ETag': '"a"'}, {'PartNumber': 2, 'ETag': '"b"'}]})
        photo.refresh_from_db()
        self.assertEqual((photo.status, photo.variants, photo.variant_ext, photo.upload_id, photo.place), ('ready', True, 'webp', '', 'Hà Nội'))
        written = [c.args[2] for c in s3.upload_fileobj.call_args_list]
        self.assertEqual(sorted(k.rsplit('.', 2)[1] for k in written), ['display', 'full', 'thumb'])
        self.assertTrue(response.data['thumb_url'].endswith('?size=thumb'))
        self.assertEqual(self.client.post(f'/api/uploads/{photo.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json').status_code, 400)  # once
        # A "photo" that isn't one is deleted, not kept
        self.start()
        fake = Photo.objects.get(status='uploading')
        objects[fake.object_key] = b'<html>not an image</html>' * 4
        self.assertEqual(self.client.post(f'/api/uploads/{fake.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json').status_code, 400)
        self.assertFalse(Photo.objects.filter(pk=fake.pk).exists())

    @override_settings(MEDIA_PROCESSING='lambda')
    @patch('photos.uploads.storage')
    def test_lambda_reports_through_signed_webhook(self, storage):
        import hashlib, hmac, json, time
        objects = {}
        storage.return_value = fake_s3(objects)
        self.start()
        photo = Photo.objects.get()
        objects[photo.object_key] = jpeg_bytes()
        response = self.client.post(f'/api/uploads/{photo.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json')
        self.assertEqual((response.data['status'], response.data['thumb_url']), ('processing', response.data['url']))  # original meanwhile
        def report(body, secret='s3cret', ts=None):
            ts = str(ts or int(time.time()))
            raw = json.dumps(body).encode()
            sig = hmac.new(secret.encode(), f'{ts}.'.encode() + raw, hashlib.sha256).hexdigest()
            return self.client.generic('POST', '/api/internal/media-processed/', raw, content_type='application/json', HTTP_X_MEDIA_TIMESTAMP=ts, HTTP_X_MEDIA_SIGNATURE=sig)
        with override_settings(MEDIA_WEBHOOK_SECRET='s3cret'):
            self.assertEqual(report({'key': photo.object_key, 'status': 'ready'}, secret='wrong').status_code, 403)
            self.assertEqual(report({'key': photo.object_key, 'status': 'ready'}, ts=int(time.time()) - 3600).status_code, 403)  # stale
            response = report({'key': photo.object_key, 'status': 'ready', 'width': 1600, 'height': 1200})
            self.assertEqual((response.status_code, response.json()), (200, {'ok': True}))
            self.assertEqual(report({'key': 'media/c1/p/gone.jpg', 'status': 'ready'}).json(), {'ok': False})
        photo.refresh_from_db()
        self.assertEqual((photo.status, photo.variants, photo.width), ('ready', True, 1600))
        with override_settings(MEDIA_WEBHOOK_SECRET=''):  # not configured: nobody gets in
            self.assertEqual(report({'key': photo.object_key, 'status': 'failed'}, secret='').status_code, 403)

    @patch('photos.uploads.storage')
    def test_uploads_attach_when_the_memory_is_saved(self, storage):
        objects = {}
        storage.return_value = fake_s3(objects)
        ids = []
        for user in (self.alice, self.bob):  # either partner's uploads
            self.client.force_authenticate(user)
            self.start()
            photo = Photo.objects.filter(uploaded_by=user).get()
            objects[photo.object_key] = jpeg_bytes()
            self.client.post(f'/api/uploads/{photo.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json')
            ids.append(photo.pk)
        response = self.client.post('/api/memories/', {'jar': self.jar.pk, 'title': 'Cà phê', 'date': '2026-11-30', 'uploads': ids}, format='json')
        self.assertEqual(response.status_code, 201)
        self.assertEqual(sorted(p['id'] for p in response.data['photos']), sorted(ids))
        self.assertEqual(self.client.post('/api/memories/', {'jar': self.jar.pk, 'title': 'Lại', 'date': '2026-11-30', 'uploads': ids}, format='json').status_code, 400)  # already used
        self.client.force_authenticate(self.other)
        self.start()
        theirs = Photo.objects.get(uploaded_by=self.other)
        self.client.force_authenticate(self.alice)
        self.assertEqual(self.client.post('/api/memories/', {'jar': self.jar.pk, 'title': 'X', 'date': '2026-11-30', 'uploads': [theirs.pk]}, format='json').status_code, 400)
        self.assertEqual(Memory.objects.count(), 1)  # the failed saves left nothing behind
        # Adding to an existing memory: the photo belongs to it from the start; moving jars never moves it
        memory = Memory.objects.get()
        self.start(memory=memory.pk)
        added = Photo.objects.get(status='uploading', uploaded_by=self.alice)
        self.assertEqual(added.memory, memory)
        from jars.models import Jar
        other_jar = Jar.objects.create(cabinet=self.jar.cabinet, name='Du lịch')
        before = Photo.objects.filter(memory=memory).values_list('object_key', flat=True)
        self.client.patch(f'/api/memories/{memory.pk}/', {'jar': other_jar.pk}, format='json')
        self.assertEqual(sorted(before), sorted(Photo.objects.filter(memory=memory).values_list('object_key', flat=True)))
        storage.return_value.copy_object.assert_not_called()

    @patch('photos.uploads.storage')
    def test_batch_start_and_complete(self, storage):
        objects = {}
        storage.return_value = s3 = fake_s3(objects)
        photo_bytes = jpeg_bytes((300, 200))
        n = len(photo_bytes)
        response = self.client.post('/api/uploads/batch/', {'files': [{'content_type': 'image/jpeg', 'size': n, 'latitude': 21.0, 'longitude': 105.8, 'place': 'Hà Nội'}] + [{'content_type': 'image/jpeg', 'size': n}] * 19 + [{'content_type': 'video/mp4', 'size': 20 * 1024 * 1024}]}, format='json')
        self.assertEqual(response.status_code, 201)
        uploads = response.data['uploads']
        # Small photos: one signed PUT each, no S3 call to start; only the 20 MB video starts a multipart upload (3 parts)
        self.assertEqual((len(uploads), [len(u['parts']) for u in uploads][-1], s3.create_multipart_upload.call_count), (21, 3, 1))
        self.assertEqual((uploads[0]['headers'], uploads[-1]['headers']), ({'Content-Type': 'image/jpeg'}, {}))
        photos = {p.pk: p for p in Photo.objects.all()}
        self.assertEqual((photos[uploads[0]['id']].place, photos[uploads[1]['id']].latitude), ('Hà Nội', None))
        for u in uploads[:-2]:  # 19 good photos
            objects[photos[u['id']].object_key] = photo_bytes
        objects[photos[uploads[-2]['id']].object_key] = b'x' * n  # a bad one: right size, not a photo
        objects[photos[uploads[-1]['id']].object_key] = b'\x00\x00\x00\x18ftypisom' + b'\x00' * 40
        body = {'uploads': [{'id': u['id'], 'parts': [{'number': p['number'], 'etag': f'e{p["number"]}'} for p in u['parts']]} for u in uploads] + [{'id': 999999, 'parts': [{'number': 1, 'etag': 'x'}]}]}
        results = self.client.post('/api/uploads/complete/', body, format='json').data['results']
        self.assertEqual(len(results), 22)
        self.assertEqual(sum('photo' in r for r in results), 20)  # 19 photos + the video
        self.assertEqual([r['error'] for r in results if 'error' in r], ['Tệp không đúng định dạng hoặc quá lớn.', 'Không tìm thấy tệp tải lên.'])
        self.assertEqual(results[-2]['photo']['status'], 'ready')  # the video
        self.assertEqual(s3.complete_multipart_upload.call_count, 1)  # only the video was multipart
        self.assertEqual(Photo.objects.filter(status='ready').count(), 20)  # inline processing here; the bad one is gone
        self.assertEqual(self.client.post('/api/uploads/batch/', {'files': [{'content_type': 'image/jpeg', 'size': 10}] * 31}, format='json').status_code, 400)
        self.assertEqual(self.client.post('/api/uploads/batch/', {'files': [{'content_type': 'image/jpeg', 'size': 10, 'memory': 999999}]}, format='json').status_code, 400)

    def test_bootstrap_matches_the_separate_lists(self):
        self.client.force_authenticate(self.alice)
        Memory.objects.create(jar=self.jar, author=self.alice, title='Một', date='2026-11-01')
        data = self.client.get('/api/bootstrap/').data
        for key, path in [('cabinets', 'cabinets/'), ('jars', 'jars/'), ('memories', 'memories/'), ('events', 'events/'), ('quiz', 'quiz-questions/')]:
            self.assertEqual(data[key], self.client.get(f'/api/{path}').data, key)
        self.assertEqual(data['couple'], self.client.get('/api/couples/').data[0])
        self.assertEqual(data['me'], self.client.get('/api/users/me/').data)
        self.assertEqual(data['shop'], self.client.get('/api/shop/').data)
        lonely = User.objects.create_user('lonely', password='pw-lonely-123')
        self.client.force_authenticate(lonely)
        data = self.client.get('/api/bootstrap/').data
        self.assertEqual((data['couple'], data['invites']), (None, {'received': [], 'sent': []}))

    @patch('photos.uploads.storage')
    def test_small_file_is_one_signed_put(self, storage):
        objects = {}
        storage.return_value = s3 = fake_s3(objects)
        data = jpeg_bytes((300, 200))
        start = self.start(size=len(data))
        self.assertEqual(start.status_code, 201)
        url = start.data['parts'][0]['url']
        self.assertEqual((len(start.data['parts']), start.data['headers']), (1, {'Content-Type': 'image/jpeg'}))
        self.assertIn('X-Amz-SignedHeaders=content-length%3Bcontent-type%3Bhost', url)  # S3 rejects any other size or type
        self.assertNotIn('uploadId', url)
        s3.create_multipart_upload.assert_not_called()
        photo = Photo.objects.get()
        self.assertEqual((photo.upload_id, photo.size), ('', len(data)))
        fresh = self.client.post(f'/api/uploads/{photo.pk}/parts/', {'numbers': [1]}, format='json').data['parts']
        self.assertEqual(len(fresh), 1)  # an expired URL can be re-signed
        self.assertEqual(self.client.post(f'/api/uploads/{photo.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json').status_code, 400)  # nothing uploaded yet
        objects[photo.object_key] = data
        s3.get_object.reset_mock()
        response = self.client.post(f'/api/uploads/{photo.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json')
        self.assertEqual((response.status_code, response.data['status']), (200, 'ready'))
        s3.complete_multipart_upload.assert_not_called()
        self.assertEqual([c.kwargs.get('Range') for c in s3.get_object.call_args_list][0], 'bytes=0-31')  # one read to finish (then the inline WebP copies)
        self.start(size=len(data))  # a different size than declared is refused
        other = Photo.objects.get(status='uploading')
        objects[other.object_key] = data + b'more'
        self.assertEqual(self.client.post(f'/api/uploads/{other.pk}/complete/', {'parts': [{'number': 1, 'etag': 'x'}]}, format='json').status_code, 400)
        self.assertFalse(Photo.objects.filter(pk=other.pk).exists())

    def test_bootstrap_on_this_day_and_quiz_waiting(self):
        from datetime import timedelta
        from django.utils import timezone
        from quizzes.models import Question
        today = timezone.localdate()
        def made(day, title):
            return Memory.objects.create(jar=self.jar, author=self.alice, title=title, date=day)
        week = made(today - timedelta(days=7), 'Tuần trước')
        two_years = made(today.replace(year=today.year - 2) if not (today.month == 2 and today.day == 29) else today - timedelta(days=730), 'Hai năm')
        made(today - timedelta(days=3), 'Không phải ngày này')
        Question.objects.create(couple=self.couple, author=self.bob, text='?', choices=['a', 'b'], correct=0)  # waits for Alice
        self.client.force_authenticate(self.alice)
        data = self.client.get('/api/bootstrap/?memories=recent').json()
        self.assertNotIn('quiz', data)  # the quiz tab loads its own questions
        self.assertEqual(data['quiz_waiting'], 1)
        groups = {(g['kind'], g['years']): [m['title'] for m in g['memories']] for g in data['on_this_day']}
        self.assertEqual(groups[('week', 0)], [week.title])
        if not (today.month == 2 and today.day == 29):
            self.assertEqual(groups[('year', 2)], [two_years.title])
        self.assertNotIn(('year', 1), groups)  # no memory that day: left out
        self.assertNotIn('comments', data['on_this_day'][0]['memories'][0])  # compact
        self.client.force_authenticate(self.bob)
        self.assertEqual(self.client.get('/api/bootstrap/?memories=recent').json()['quiz_waiting'], 0)  # his own question
        self.assertIn('quiz', self.client.get('/api/bootstrap/').json())  # apps from before still get it

    @patch('photos.uploads.storage')
    def test_abandoned_and_removed_uploads_are_cleaned_up(self, storage):
        from datetime import timedelta
        from django.utils import timezone
        storage.return_value = s3 = fake_s3({})
        self.start()
        old = Photo.objects.get()
        Photo.objects.filter(pk=old.pk).update(created_at=timezone.now() - timedelta(days=2))
        self.start()  # the next upload clears the couple's day-old leftovers
        self.assertFalse(Photo.objects.filter(pk=old.pk).exists())
        s3.abort_multipart_upload.assert_called_with(Bucket=ANY, Key=old.object_key, UploadId='up-1')
        current = Photo.objects.get()
        self.assertEqual(self.client.delete(f'/api/uploads/{current.pk}/').status_code, 204)  # removed before saving
        self.assertFalse(Photo.objects.exists())

GOOGLE_CLAIMS = {'sub': '1234567890', 'email': 'An.Nguyen@gmail.com', 'email_verified': True, 'name': 'An Nguyễn'}

@override_settings(GOOGLE_CLIENT_ID='test-client.apps.googleusercontent.com')
class GoogleLoginTests(APITestCase):
    @patch('google.oauth2.id_token.verify_oauth2_token', return_value=GOOGLE_CLAIMS)
    def test_signup_then_login_with_same_google_account(self, verify):
        response = self.client.post('/api/auth/google/', {'credential': 'id-token'})
        self.assertEqual(response.status_code, 201)
        self.assertTrue(response.data['created'])
        self.assertEqual(response.data['user']['display_name'], 'An Nguyễn')
        self.assertEqual(verify.call_args.args[2], 'test-client.apps.googleusercontent.com')
        self.assertEqual(verify.call_args.kwargs['clock_skew_in_seconds'], 60)
        user = User.objects.get(google_sub='1234567890')
        self.assertEqual(user.email, 'an.nguyen@gmail.com')
        self.assertFalse(user.has_usable_password())
        again = self.client.post('/api/auth/google/', {'credential': 'id-token'})
        self.assertEqual(again.status_code, 200)
        self.assertFalse(again.data['created'])
        self.assertEqual(again.data['token'], response.data['token'])
        self.assertEqual(User.objects.count(), 1)
        self.client.credentials(HTTP_AUTHORIZATION=f'Token {again.data["token"]}')
        self.assertEqual(self.client.get('/api/users/me/').data['id'], user.pk)

    @patch('google.oauth2.id_token.verify_oauth2_token', return_value=GOOGLE_CLAIMS)
    def test_username_collision_gets_suffix(self, verify):
        User.objects.create_user(username='an.nguyen@gmail.com', password='Str0ng-pass!', display_name='Someone')
        self.assertEqual(self.client.post('/api/auth/google/', {'credential': 'id-token'}).status_code, 201)
        self.assertTrue(User.objects.get(google_sub='1234567890').username.startswith('an.nguyen@gmail.com-'))

    @patch('google.oauth2.id_token.verify_oauth2_token', side_effect=ValueError('bad signature'))
    def test_invalid_token_rejected(self, verify):
        self.assertEqual(self.client.post('/api/auth/google/', {'credential': 'forged'}).status_code, 400)
        self.assertFalse(User.objects.exists())

    @patch('google.oauth2.id_token.verify_oauth2_token', return_value={**GOOGLE_CLAIMS, 'email_verified': False})
    def test_unverified_email_rejected(self, verify):
        self.assertEqual(self.client.post('/api/auth/google/', {'credential': 'id-token'}).status_code, 400)

    @override_settings(GOOGLE_CLIENT_ID='')
    def test_disabled_without_client_id(self):
        self.assertEqual(self.client.get('/api/auth/config/').data, {'google_client_id': '', 'version': 'dev'})
        self.assertEqual(self.client.post('/api/auth/google/', {'credential': 'id-token'}).status_code, 400)

    @patch('google.oauth2.id_token.verify_oauth2_token')
    def test_google_unreachable_returns_503(self, verify):
        from google.auth.exceptions import TransportError
        verify.side_effect = TransportError('connect timeout')
        self.assertEqual(self.client.post('/api/auth/google/', {'credential': 'id-token'}).status_code, 503)

    def test_config_exposes_client_id(self):
        self.assertEqual(self.client.get('/api/auth/config/').data, {'google_client_id': 'test-client.apps.googleusercontent.com', 'version': 'dev'})
